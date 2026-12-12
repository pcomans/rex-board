package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	fzf "github.com/junegunn/fzf/src"
	"github.com/pcomans/rex-board/internal/records"
)

// Each workspace has a record: $REX_BOARD_HOME/.rex-board/<repo key>--<name>.json.

func (a *App) stateFile(repo, name string) string {
	return a.state + "/" + a.repoKey(repo) + "--" + name + ".json"
}

// workspaces reads every record that can be read, by file name. A broken
// record is left out: nothing can act on a workspace it can't read.
func (a *App) workspaces() []*records.Record {
	list, _ := a.scanWorkspaces()
	return list
}

// Ordinary workspace views can use partial results. Capacity decisions
// need to know if a Board record could be hiding an occupied slot.
func (a *App) scanWorkspaces() ([]*records.Record, error) {
	files, err := records.List(a.state)
	if err != nil {
		return nil, err
	}
	var list []*records.Record
	var unknown error
	for _, f := range files {
		r, err := records.Load(f)
		if strings.HasPrefix(filepath.Base(f), "board--") {
			if err != nil {
				unknown = fmt.Errorf("read Board binding %s: %w", f, err)
			} else if r.Has("board_identity") && (r.Str("board_thread") == "" || r.Str("board_channel") == "") {
				unknown = fmt.Errorf("incomplete Board binding %s", f)
				continue
			}
		}
		if err != nil {
			continue
		}
		if r.Has("board_identity") && !canonicalBinding(r) {
			continue
		}
		list = append(list, r)
	}
	return list, unknown
}

// active lists the workspaces open in a tab.
func (a *App) active() []*records.Record {
	var list []*records.Record
	for _, r := range a.workspaces() {
		if r.Str("status") == "active" && r.Str("window_id") != "" {
			list = append(list, r)
		}
	}
	return list
}

// id is a record's REPO-KEY/NAME, from its file name.
func id(r *records.Record) string {
	return strings.Replace(strings.TrimSuffix(filepath.Base(r.File), ".json"), "--", "/", 1)
}

// findWS finds a workspace's record by name (or REPO-KEY/NAME), else the
// active one in the tab WS_WINDOW, else the one whose folder holds WS_CWD
// (or the current folder).
func (a *App) findWS(want string) (*records.Record, Status) {
	if want != "" {
		if k, n, ok := strings.Cut(want, "/"); ok && k != "" && n != "" {
			if r, ok := records.Read(a.state + "/" + k + "--" + n + ".json"); ok {
				return r, Status{}
			}
		}
		var hits []*records.Record
		var ids []string
		for _, r := range a.workspaces() {
			if r.Str("name") == want {
				hits = append(hits, r)
				ids = append(ids, id(r))
			}
		}
		switch {
		case len(hits) == 1:
			return hits[0], Status{}
		case len(hits) > 1:
			return nil, refuse("more than one workspace is named '%s'; use one of: %s", want, strings.Join(ids, ", "))
		}
		return nil, refuse("no workspace named '%s'", want)
	}
	if w := os.Getenv("WS_WINDOW"); w != "" {
		for _, r := range a.active() {
			if r.Str("window_id") == w {
				return r, Status{}
			}
		}
	}
	dir := env("WS_CWD", "")
	if dir == "" {
		dir, _ = os.Getwd()
	}
	for _, r := range a.workspaces() {
		if p := r.Str("path"); p != "" && (dir == p || strings.HasPrefix(dir, p+"/")) {
			return r, Status{}
		}
	}
	return nil, refuse("not inside a workspace; pass its name (see 'rex-board list')")
}

// fzfPick shows a list with fzf, built in: arrow keys, click to select,
// double-click to pick, type to filter. Input is "label<TAB>value" lines. It
// returns what was typed and the chosen value (empty if nothing matched). ok
// is false if it was cancelled or fzf couldn't run.
func fzfPick(header, input string) (query, chosen string, ok bool) {
	opts, err := fzf.ParseOptions(true, []string{"--layout=reverse", "--height=~90%", "--info=inline-right",
		"--header=" + header, "--header-first", "--prompt=filter> ", "--pointer=▶",
		"--delimiter=\t", "--with-nth=1", "--no-sort", "--cycle",
		"--print-query", "--bind", "enter:accept-or-print-query"})
	if err != nil { // only a bad $FZF_DEFAULT_OPTS
		fmt.Fprintln(os.Stderr, err)
		return "", "", false
	}
	lines := strings.Split(strings.TrimSuffix(input, "\n"), "\n")
	opts.Input = make(chan string, len(lines))
	for _, l := range lines {
		opts.Input <- l
	}
	close(opts.Input)
	var out []string
	opts.Printer = func(s string) { out = append(out, s) }
	code, err := fzf.Run(opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if code != fzf.ExitOk && code != fzf.ExitNoMatch || len(out) == 0 {
		return "", "", false
	}
	query = out[0]
	if len(out) > 1 {
		chosen = out[1]
		if _, v, tab := strings.Cut(chosen, "\t"); tab {
			chosen = v
		}
	}
	return query, chosen, true
}
