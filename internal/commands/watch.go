package commands

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pcomans/rex-board/internal/claude"
	"github.com/pcomans/rex-board/internal/epoch"
	"github.com/pcomans/rex-board/internal/fsevents"
	"github.com/pcomans/rex-board/internal/git"
	"github.com/pcomans/rex-board/internal/records"
	"github.com/pcomans/rex-board/internal/rex"
)

// ---------- the background process ----------
// watch follows Rex's events over its socket, and file changes in the
// workspaces folder, and acts on each as it comes:
//
//   - a tab or session closed: reconcile, which checks again a few seconds
//     later before it acts
//   - a tab renamed: the workspace takes the name
//   - an agent reporting work, or a file changing in a workspace: that's
//     activity, and a tab whose label ends in a clock loses it
//   - the layout changing: the snapshot is saved, a few seconds after the
//     last change
//
// A slow round, every few minutes, does what no event announces: PR badges,
// commits, Claude transcripts, ready checkouts, and anything missed. After
// connecting, or reconnecting to a server that restarted, it reads
// everything again and runs a round at once.

// roundEvery is how often the slow round runs: REX_BOARD_REFRESH_SECONDS,
// unless it isn't a positive number, else five minutes.
func roundEvery() time.Duration {
	if d := seconds("REX_BOARD_REFRESH_SECONDS", 300); d > 0 {
		return d
	}
	return 300 * time.Second
}

// watcher is what the background process keeps in memory.
type watcher struct {
	*App
	badges    badges
	views     map[string]rex.View // by session: the last view read, for sessions holding workspaces
	activity  map[string]int64    // by workspace folder: the newest activity seen, in epoch seconds
	recs      []*records.Record   // the active workspaces, read again when the state folder changes
	real      []string            // their folders, symlinks resolved, as file changes name them
	recsAt    time.Time           // the state folder's time when recs were read
	snapDue   <-chan time.Time    // when the snapshot is to be saved, after layout changes
	reloads   <-chan []string
	stopping  bool
	uncertain map[string]bool // managed panes with unknown occupancy on reconnect
	staleDays float64
}

func (a *App) newWatcher() *watcher {
	staleDays, err := strconv.ParseFloat(os.Getenv("REX_BOARD_STALE_DAYS"), 64)
	if err != nil {
		staleDays = 0
	}
	return &watcher{App: a, badges: badges{}, views: map[string]rex.View{}, activity: map[string]int64{}, staleDays: staleDays}
}

// Watch is the background process. One instance.
func (a *App) Watch() Status {
	defer func() {
		if a.board != nil {
			a.board.Stop()
		}
	}()
	if _, ok := a.onlyOne("watch"); !ok {
		return Status{}
	}
	a.leaseRex = a.rex
	w := a.newWatcher()
	if err := os.MkdirAll(a.state+"/reload", 0o700); err != nil {
		return failure(err)
	}
	var ok bool
	w.reloads, ok = fsevents.Follow(a.state+"/reload", 0.1)
	if !ok {
		a.logf("cannot watch for Board configuration reloads")
	}
	pidfile := a.state + "/watch.pid"
	pid := fmt.Sprint(os.Getpid())
	if err := writeLine(pidfile, pid); err != nil {
		return failure(err)
	}
	defer os.Remove(pidfile)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sigs
		if readTrim(pidfile) == pid {
			os.Remove(pidfile) // exiting either way
		}
		a.boardMu.Lock()
		if a.board != nil {
			a.board.Stop()
		}
		a.boardMu.Unlock()
		os.Exit(1)
	}()
	files, ok := fsevents.Follow(a.ws, 5)
	if !ok {
		a.logf("can't follow file changes in %s; changed files won't count as activity", a.ws)
	}
	if !a.rex.OverSocket() {
		// $REX_BOARD_REX stands in for Rex: no events to follow, and the
		// real server is never dialed. Rounds and file changes go on.
		w.follow(nil, files)
		return Status{}
	}
	base, last := a.rex, rex.Answered
	invalid := func(typ string) { a.logf("skipping malformed %s events from Rex", typ) }
	for !w.stopping {
		c, answer := rex.Follow(invalid)
		if answer != last {
			switch answer {
			case rex.NoServer:
				a.logf("Rex isn't answering; waiting for it")
			case rex.NotRex:
				a.logf("Rex answers, but not in the protocol rex-board speaks; waiting for one that does")
			}
			last = answer
		}
		if answer != rex.Answered {
			w.wait(files, 5*time.Second)
			continue
		}
		w.rex = base.Over(c)
		w.follow(c.Events, files)
		c.Close()
		if w.stopping {
			break
		}
		w.wait(files, 5*time.Second) // a server that drops each connection isn't redialed in a loop
	}
	return Status{}
}

// wait notes file changes for d, while there's no server to tell.
func (w *watcher) wait(files <-chan []string, d time.Duration) {
	end := time.After(d)
	for {
		select {
		case b := <-files:
			w.filesChanged(b, false)
		case <-w.reloads:
			w.reloadBoard()
			if w.stopping {
				return
			}
		case <-end:
			return
		}
	}
}

func (w *watcher) reloadBoard() {
	data, err := os.ReadFile(w.state + "/reload/config")
	if err != nil {
		w.logf("Board reload: %v", err)
		return
	}
	old := w.board
	w.stopping = len(data) == 0
	if err := w.loadBoard(string(data)); err != nil {
		w.logf("Board disabled on reload: %v", err)
	}
	if old != nil {
		for _, r := range w.workspaces() {
			if old.routed(r) && hasLocalClaim(r) && (w.board == nil || !w.board.routed(r)) {
				if err := w.expireLease(r.File, leaseOwner(r), r.Str("board_until")); err != nil {
					w.logf("retiring claim: %v", err)
				}
			}
		}
	}
}

// follow handles events until they end, which a nil channel never does.
// Everything Rex said before is read again: the server may have restarted
// meanwhile.
func (w *watcher) follow(events <-chan rex.Event, files <-chan []string) {
	w.views = map[string]rex.View{}
	w.resync()
	w.round()
	tick := time.NewTicker(roundEvery())
	defer tick.Stop()
	var boardFeed <-chan boardInput
	connect := func() {
		boardFeed = nil
		if w.board != nil {
			boardFeed = w.board.Start(w.App)
		}
	}
	connect()
	for {
		select {
		case e, ok := <-events:
			if !ok {
				return
			}
			w.handle(e)
		case b := <-files:
			w.filesChanged(b, true)
		case <-w.reloads:
			w.reloadBoard()
			if w.stopping {
				return
			}
			w.resync()
			connect()
		case in := <-boardFeed:
			w.handleBoard(in)
		case <-tick.C:
			w.round()
		case <-w.snapDue:
			w.snapDue = nil
			w.saveSnapshot(w.readTabs())
			w.checkResumes()
		}
	}
}

// round is the slow round.
func (w *watcher) round() {
	t := w.readTabs()
	w.reconcile(t)
	w.pruneDeadRecords()
	w.saveSnapshot(t)
	w.relabelAll()
	for _, r := range w.listRepos() {
		if st := w.Spare([]string{r}); st.Msg != "" {
			w.logf("ready checkout of %s: %s", r, st.Msg)
		}
	}
}

// Refresh keeps repo sessions labeled with the repo name, and workspace
// tabs with "name · PR#123 open", once.
func (a *App) Refresh() Status {
	w := a.newWatcher()
	w.refreshActivity()
	w.relabelAll()
	return Status{}
}

// handle acts on one of Rex's events. An event never decides on its own
// that a tab is gone: reconcile asks Rex, twice.
func (w *watcher) handle(e rex.Event) {
	switch e.Type {
	case "window_closed", "session_destroyed":
		if e.Type == "session_destroyed" {
			delete(w.views, e.Session)
		}
		w.reconcile(w.readTabs())
	case "session_view_changed":
		if v0, seen := w.views[e.Session]; seen && e.Revision > v0.Revision {
			w.readView(e.Session)
		}
		w.snapshotSoon()
	case "session_created":
		w.snapshotSoon()
	case "session_label_changed":
		w.labelRepoSessions([]rex.Session{{ID: e.Session, Label: e.Label}})
		w.snapshotSoon()
	case "window_label_changed":
		if r := w.workspaceIn(e.Session, e.Window); r != nil { // other tabs cost no call
			w.readView(e.Session)
			w.relabel(r, false)
		}
		w.snapshotSoon()
	case "event_dropped":
		// Whatever it said is read again: a close it may have been is
		// reconciled, and agents' states are read where they are.
		if _, seen := w.views[e.Session]; seen {
			w.readView(e.Session)
		}
		w.resync()
		w.reconcile(w.readTabs())
	case "program_resume_changed":
		if r := w.workspaceOfBlock(e.Session, e.Block); r != nil && w.board != nil && w.board.routed(r) && !r.Has("board_session") {
			w.captureSession(r, e.Block)
		}
	case "program_status_changed":
		w.agentReported(e.Session, e.Block, e.Status)
	}
}

// snapshotSoon saves the snapshot 5 seconds from the first of a burst of
// layout changes (every pane focused, split or closed): one save per burst.
func (w *watcher) snapshotSoon() {
	if w.snapDue == nil {
		w.snapDue = time.After(5 * time.Second)
	}
}

// ---- the model

// activeCached are the active workspaces, read again only when a record
// has been written since.
func (w *watcher) activeCached() []*records.Record {
	st, err := os.Stat(w.state)
	if err != nil || !st.ModTime().Equal(w.recsAt) || w.recs == nil {
		w.recs = w.active()
		w.real = make([]string, len(w.recs))
		for i, r := range w.recs {
			w.real[i] = r.Str("path")
			if p, err := filepath.EvalSymlinks(w.real[i]); err == nil {
				w.real[i] = p
			}
		}
		if err == nil {
			w.recsAt = st.ModTime()
		}
	}
	return w.recs
}

// readView reads a session's view again. If Rex can't answer, the old view
// is dropped, to be read when next needed.
func (w *watcher) readView(sid string) {
	if v, ok := w.rex.SessionView(sid); ok {
		w.views[sid] = v
	} else {
		delete(w.views, sid)
	}
}

// window is a workspace's tab as Rex last showed it. ok is false if Rex
// can't say or the tab isn't there.
func (w *watcher) window(sid, wid string) (rex.Window, bool) {
	if _, seen := w.views[sid]; !seen {
		w.readView(sid)
	}
	return rex.FindWindow(w.views[sid].Windows, wid)
}

// workspaceIn is the workspace whose tab is wid, or nil.
func (w *watcher) workspaceIn(sid, wid string) *records.Record {
	for _, r := range w.activeCached() {
		if r.Str("session_id") == sid && r.Str("window_id") == wid {
			return r
		}
	}
	return nil
}

// workspaceOfBlock is the workspace whose tab holds the pane, or nil. A pane
// Rex hasn't shown yet in a workspace's session makes it read the view again.
func (w *watcher) workspaceOfBlock(sid, bid string) *records.Record {
	for again := false; ; again = true {
		ours := false
		for _, r := range w.activeCached() {
			if r.Str("session_id") != sid {
				continue
			}
			ours = true
			if win, ok := w.window(sid, r.Str("window_id")); ok && slices.Contains(win.Blocks(), bid) {
				return r
			}
		}
		if !ours || again {
			return nil
		}
		w.readView(sid)
	}
}

// refreshActivity samples the activity used by tab labels.
func (w *watcher) refreshActivity() {
	for _, r := range w.activeCached() {
		sid := r.Str("session_id")
		if win, ok := w.window(sid, r.Str("window_id")); ok {
			w.noteActivity(r, agentActive(w.rex, sid, win.Blocks()))
		}
	}
}

// Only the serialized watch loop can conclude that an unpublished launch
// was interrupted. A separate refresh may see it while Rex is opening it.
func (w *watcher) resync() {
	w.refreshActivity()
	w.uncertain = make(map[string]bool)
	if w.board != nil {
		for _, r := range w.workspaces() {
			if !w.board.routed(r) {
				continue
			}
			if r.Has("board_launch") && r.Str("status") != "active" {
				// No publication means the wrapper cannot start an agent.
				w.cancelLaunch(r)
				w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
			}
			if orphanReservation(r) {
				if err := records.Update(r.File, func(cur *records.Record) {
					if orphanReservation(cur) {
						cur.SetString("board_reserved", "false")
					}
				}); err != nil {
					w.logf("Board reservation: %v", err)
				}
			}
			if r.Str("board_pending_notice") == "true" || (r.Str("status") == "active" && r.Str("board_need_prompt") == "true") {
				w.board.retryTask(r.Str("board_channel"), r.Str("board_thread"))
			}
		}
	}
	for _, r := range w.activeCached() {
		sid := r.Str("session_id")
		if w.board == nil || !w.board.routed(r) {
			continue
		}
		win, _ := w.window(sid, r.Str("window_id"))
		blocks := managedBlocks(r, win)
		name, known := w.foregroundAgent(sid, blocks)
		if !known || (name != "" && name != r.Str("agent")) {
			w.uncertain[r.File] = true
			continue
		}
		if r.Str("board_need_prompt") == "true" {
			continue
		}
		if name != "" && len(blocks) == 1 {
			states, ok := w.rex.ProgramStatus(sid, blocks[0])
			if ok && len(states) == 1 {
				w.captureSession(r, blocks[0])
				w.applyBoardStatus(r, blocks[0], states[0])
			}
		}
		if deliveryPending(r) {
			continue
		}
		if name == "" && (r.Str("board_running") == "true" || r.Str("board_reserved") == "true") {
			_ = records.Update(r.File, func(r *records.Record) {
				r.SetString("board_running", "false")
				r.SetString("board_reserved", "false")
				r.SetString("board_need_resume", "true")
			})
		}
	}
}

// ---- activity

// working is true for the states that mean an agent is doing something:
// working, waiting on you, or failing. A resumed agent reports "idle" just
// by starting, and "done" ends a turn whose "working" was seen already.
func working(state string) bool { return state == "working" || state == "blocked" || state == "error" }

// agentActive is when an agent in these panes last reported working, in
// epoch seconds, as Rex holds it now; 0 if none did or Rex can't say.
func agentActive(r *rex.Rex, sid string, blocks []string) int64 {
	var newest int64
	for _, b := range blocks {
		states, _ := r.ProgramStatus(sid, b)
		for _, s := range states {
			if t, ok := epoch.Parse(s.UpdatedAt); ok && working(s.State) {
				newest = max(newest, t)
			}
		}
	}
	return newest
}

// agentReported notes an agent's report as it happens.
func (w *watcher) agentReported(sid, bid string, s rex.Status) {
	r := w.workspaceOfBlock(sid, bid)
	if r != nil && r.Str("board_thread") != "" {
		w.boardAgentStatus(sid, bid, r, s)
	}
	t, ok := epoch.Parse(s.UpdatedAt)
	if !ok || !working(s.State) {
		return
	}
	if r != nil {
		w.noteActivity(r, t)
	}
}

// filesChanged notes the workspaces that file changes are in, counting only
// files git doesn't ignore: build output, dependencies and agents'
// bookkeeping (such as .claude/scheduled_tasks.lock) aren't work. A
// workspace with activity in the last freshFor seconds isn't checked again.
// With relabel, a tab that ends in a clock loses it.
func (w *watcher) filesChanged(paths []string, relabel bool) {
	recs := w.activeCached()
	now := time.Now().Unix()
	changed := map[int][]string{}
	for _, p := range paths {
		if i, ok := workspaceOf(p, w.real); ok && p != w.real[i] && now-w.activity[recs[i].Str("path")] >= freshFor {
			rel := strings.TrimPrefix(p, w.real[i]+"/")
			if !slices.Contains(changed[i], rel) {
				changed[i] = append(changed[i], rel)
			}
		}
	}
	for i, rels := range changed {
		if any, ok := git.AnyUnignored(w.real[i], rels); !ok || !any {
			continue
		}
		if relabel {
			w.noteActivity(recs[i], now)
		} else {
			w.activity[recs[i].Str("path")] = max(w.activity[recs[i].Str("path")], now)
		}
	}
}

// freshFor is how many seconds a workspace's activity stays fresh enough that
// file changes in it aren't checked.
const freshFor = 600

// workspaceOf is the index of the folder in dirs that a changed path is in,
// unless it's inside git's own files. ok is false if it's in none.
func workspaceOf(p string, dirs []string) (int, bool) {
	if strings.Contains(p+"/", "/.git/") {
		return 0, false
	}
	best, found := 0, false
	for i, d := range dirs {
		if (p == d || strings.HasPrefix(p, d+"/")) && (!found || len(d) > len(dirs[best])) {
			best, found = i, true
		}
	}
	return best, found
}

// noteActivity remembers activity at t in a workspace. A tab that ends in a
// clock and is no longer stale is relabeled at once.
func (w *watcher) noteActivity(r *records.Record, t int64) {
	dir := r.Str("path")
	if t <= w.activity[dir] {
		return
	}
	w.activity[dir] = t
	if win, ok := w.window(r.Str("session_id"), r.Str("window_id")); ok && strings.HasSuffix(win.Label, " "+staleMark) && !w.stale(r) {
		w.relabel(r, false)
	}
}

// lastActive is a workspace's newest activity: seen by this process, kept
// in its record (since Rex forgets agents' reports on restart), or its
// creation or restore.
func (w *watcher) lastActive(r *records.Record) (seen, saved int64) {
	for _, k := range []string{"last_active", "created_at"} {
		if t, ok := epoch.Parse(r.Str(k)); ok {
			saved = max(saved, t)
		}
	}
	return w.activity[r.Str("path")], saved
}

// stale is true when nothing has happened in a workspace for staleDays.
func (w *watcher) stale(r *records.Record) bool {
	seen, saved := w.lastActive(r)
	return float64(time.Now().Unix()-max(seen, saved)) > w.staleDays*86400
}

// slowActivity notes what no event announces: the workspace's last commit,
// and the last message in Claude Code's newest session transcript, for
// agents that don't report to Rex.
func (w *watcher) slowActivity(r *records.Record) {
	dir := r.Str("path")
	var t int64
	if c, ok := git.LastCommit(dir); ok {
		t = c
	}
	if tr, ok := claude.NewestTranscript(w.claude, dir); ok {
		if m, ok := claude.LastMessage(tr); ok {
			t = max(t, m)
		}
	}
	w.activity[dir] = max(w.activity[dir], t)
}

// ---- labels

// relabelAll labels repo sessions and every workspace tab, looking up PR
// badges and slow activity first.
func (w *watcher) relabelAll() {
	w.migrate()
	sessions, ok := w.rex.Sessions()
	if !ok {
		return
	}
	w.labelRepoSessions(sessions)
	for _, r := range w.activeCached() {
		if w.relabel(r, true) {
			w.readView(r.Str("session_id"))
		}
	}
}

// labelRepoSessions puts back the repo name on any repo session among these
// that lost it.
func (w *watcher) labelRepoSessions(sessions []rex.Session) {
	for _, repo := range w.listRepos() {
		sid, label := readTrim(w.sessionFile(repo)), w.repoLabel(repo)
		if sid == "" {
			continue
		}
		for _, s := range sessions {
			if s.ID == sid && s.Label != "" && s.Label != label {
				w.rex.RenameSession(sid, label)
			}
		}
	}
}

// relabel gives a tab its Board state or conversation icon, its PR badge,
// and the user-chosen display name. With slow, its PR badge and slow
// activity are looked up first; otherwise the badge is the one the last
// round found, or the one the tab shows, since only the slow round looks
// badges up.
// A tab renamed in Rex keeps its new name as the workspace's display name;
// rex-board only adds the mark and the PR state around it. renamed is true
// if the tab was relabeled.
func (w *watcher) relabel(r *records.Record, slow bool) (renamed bool) {
	sid, wid := r.Str("session_id"), r.Str("window_id")
	win, ok := w.window(sid, wid)
	current := win.Label
	if !ok || current == "" {
		return false // tab was closed outside rex-board, or Rex can't say
	}
	dir := r.Str("path")
	if slow && (r.Str("board_thread") == "" || isTask(r)) {
		commit, branch, _ := git.Head(dir)
		if branch == "" {
			branch = r.Str("branch")
		}
		w.badges.get(w.App, dir, branch, commit)
		w.slowActivity(r)
	}
	display := r.Or("display", "name")
	typed := strings.TrimSuffix(trimWorkspaceMark(current), " "+staleMark)
	typed, badge, _ := strings.Cut(typed, " · ")
	if typed != "" && typed != display {
		display = typed
		if err := records.Update(r.File, func(r *records.Record) { r.SetString("display", display) }); err != nil {
			w.logf("%s: can't keep the tab's new name: %v", r.Str("name"), err)
		}
	}
	if b, seen := w.badges[dir]; seen {
		badge = b.text // else the tab keeps the badge it shows, if any
	}
	want := workspaceMark(r) + " " + display
	if badge != "" {
		want += " · " + badge
	}
	if r.Str("board_thread") == "" && w.stale(r) {
		want += " " + staleMark
	}
	renamed = current != want
	if renamed {
		w.rex.RenameWindow(sid, wid, want)
	}
	// Keep the newest activity in the record, once a round or when the label
	// changed, so it outlives this process.
	if seen, saved := w.lastActive(r); seen > saved && (slow || renamed) {
		if err := records.Update(r.File, func(r *records.Record) { r.SetString("last_active", epoch.Format(seen)) }); err != nil {
			w.logf("%s: can't note its last activity: %v", r.Str("name"), err)
		}
	}
	return renamed
}
