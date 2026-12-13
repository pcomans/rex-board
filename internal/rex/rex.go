// Package rex talks to the Rex server: over its socket from background
// processes, through the rex CLI from commands you run (which may start a
// server) and wherever $REX_BOARD_REX stands in for Rex.
package rex

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pcomans/rex-board/internal/run"
)

// Rex is the Rex server rex-board talks to.
type Rex struct {
	// Run runs rex with args and returns its stdout, with rex's errors shown
	// on our stderr if showErrors is set. ok is false if rex failed. Tests
	// replace it with a stand-in.
	Run func(showErrors bool, args ...string) (out []byte, ok bool)

	// sock, if set, is the connection the methods that background processes
	// use go over instead of Run. It's dialed on first use, and again once a
	// connection has ended.
	sock *socket
}

type socket struct {
	mu    sync.Mutex
	conn  *Conn
	fixed bool // conn is the only one: never dial another
}

// New is the real Rex. A background process talks to the server over its
// socket, which never starts a server: an empty session list from a server
// just started would look like every tab had closed. Where $REX_BOARD_REX
// stands in for rex, it runs that instead, with --autostart=false.
func New(background bool) *Rex {
	var flags []string
	if background {
		flags = []string{"--autostart=false"}
	}
	r := &Rex{Run: func(showErrors bool, args ...string) ([]byte, bool) {
		cmd := exec.Command(Bin(), append(append([]string{}, flags...), args...)...)
		if showErrors {
			cmd.Stderr = os.Stderr
		}
		return run.Output(cmd)
	}}
	if background && os.Getenv("REX_BOARD_REX") == "" {
		r.sock = &socket{}
	}
	return r
}

// OverSocket is true if this Rex talks to the server over its socket: in
// a background process, unless $REX_BOARD_REX stands in for Rex.
func (r *Rex) OverSocket() bool { return r.sock != nil }

// Over is this Rex talking over c alone: once c ends, every call fails.
func (r *Rex) Over(c *Conn) *Rex {
	return &Rex{Run: r.Run, sock: &socket{conn: c, fixed: true}}
}

// conn is the socket's connection, or nil if no server answers.
func (r *Rex) conn() *Conn {
	s := r.sock
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		select {
		case <-s.conn.Done():
			if !s.fixed {
				s.conn = nil
			}
		default:
		}
	}
	if s.conn == nil && !s.fixed {
		s.conn, _ = Dial()
	}
	return s.conn
}

// api calls a server method over the socket.
func (r *Rex) api(method string, payload, out any) bool {
	c := r.conn()
	return c != nil && c.Call(method, payload, out)
}

// block calls a terminal pane's method over the socket.
func (r *Rex) block(sid, bid, method string, out any) bool {
	return r.api("com.superlogical.terminal."+method,
		map[string]any{"session_id": sid, "block_id": bid, "args": struct{}{}}, out)
}

// Bin is the rex command: $REX_BOARD_REX, which tests point at failing stubs
// to check that errors never delete anything, or rex.
func Bin() string {
	if b := os.Getenv("REX_BOARD_REX"); b != "" {
		return b
	}
	return "rex"
}

// FindOnPath puts the rex CLI on PATH if it isn't there: first the one
// $REX_BOARD_REX_CLI names (the config's rex setting), else one where Rex
// installs it. Processes Rex starts from init.lua don't get it on their
// PATH, or every rex command they run would fail. Unlike $REX_BOARD_REX,
// it's the real rex, so background processes still use the socket.
func FindOnPath(home string) {
	if os.Getenv("REX_BOARD_REX") != "" {
		return
	}
	if c := os.Getenv("REX_BOARD_REX_CLI"); c != "" {
		os.Setenv("PATH", filepath.Dir(c)+":"+os.Getenv("PATH"))
		return
	}
	if _, err := exec.LookPath("rex"); err == nil {
		return
	}
	cands := []string{home + "/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"}
	more, _ := filepath.Glob("/Applications/Rex*.app/Contents/Helpers/*/Contents/MacOS/rex")
	for _, c := range append(cands, more...) {
		if st, err := os.Stat(c); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			os.Setenv("PATH", filepath.Dir(c)+":"+os.Getenv("PATH"))
			return
		}
	}
}

// call runs rex and decodes its JSON answer into v. ok is false if rex
// failed or the answer isn't JSON of v's shape.
func (r *Rex) call(v any, showErrors bool, args ...string) bool {
	out, ok := r.Run(showErrors, args...)
	return ok && json.Unmarshal(out, v) == nil
}

// Session is an entry of `rex ls --json`.
type Session struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

// Window is an entry of `rex window ls --json` or of a session view.
type Window struct {
	ID             string  `json:"window_id"`
	Label          string  `json:"label"`
	FocusedBlockID string  `json:"focused_block_id"`
	Layers         []Layer `json:"layers"`
}

// Layer is a window's layer: "tiled" panes or a "floating" one.
type Layer struct {
	Kind   string  `json:"kind"`
	State  string  `json:"state"`
	Blocks []Block `json:"blocks"`
}

// Block is a pane.
type Block struct {
	ID    string `json:"block_id"`
	Label string `json:"label"`
}

// Blocks lists the window's blocks, in every layer.
func (w Window) Blocks() []string {
	var ids []string
	for _, l := range w.Layers {
		for _, b := range l.Blocks {
			ids = append(ids, b.ID)
		}
	}
	return ids
}

// Sessions is `rex ls`. ok is false if rex failed or the answer has no list
// of sessions.
func (r *Rex) Sessions() ([]Session, bool) {
	var v struct{ Sessions *[]Session }
	if r.sock != nil {
		if !r.api("session.list", struct{}{}, &v) || v.Sessions == nil {
			return nil, false
		}
		return *v.Sessions, true
	}
	if !r.call(&v, false, "ls", "--json") || v.Sessions == nil {
		return nil, false
	}
	return *v.Sessions, true
}

// Listed is true if the session is in the list.
func Listed(sessions []Session, sid string) bool {
	for _, s := range sessions {
		if s.ID == sid {
			return true
		}
	}
	return false
}

// Windows is `rex window ls` for a session. ok is false if rex failed or
// the answer has no list of windows.
func (r *Rex) Windows(sid string) ([]Window, bool) {
	if r.sock != nil {
		v, ok := r.SessionView(sid)
		return v.Windows, ok
	}
	var v View // window ls answers with the session's view
	if !r.call(&v, false, "window", "ls", "-s", sid, "--json") || v.SessionID != sid {
		return nil, false
	}
	return v.Windows, true
}

// FindWindow is the window with this id, if it's in the list.
func FindWindow(windows []Window, wid string) (Window, bool) {
	for _, w := range windows {
		if w.ID == wid {
			return w, true
		}
	}
	return Window{}, false
}

// View is a session's `session.view`. Its Revision goes up with every
// change.
type View struct {
	SessionID      string   `json:"session_id"`
	Revision       int64    `json:"revision"`
	ActiveWindowID string   `json:"active_window_id"`
	Windows        []Window `json:"windows"`
}

// SessionView asks a session for its view. ok is false if Rex can't
// answer, or answers with another session's view.
func (r *Rex) SessionView(sid string) (View, bool) {
	var v View
	var ok bool
	if r.sock != nil {
		ok = r.api("session.view", map[string]string{"session_id": sid}, &v)
	} else {
		ok = r.call(&v, false, "api", "call", "-s", sid, "session.view", "{}")
	}
	if !ok || v.SessionID != sid {
		return View{}, false
	}
	return v, true
}

// Process is a pane's `process` answer: its foreground process, and the
// processes above it, its shell first.
type Process struct {
	Foreground *Proc  `json:"foreground"`
	Ancestors  []Proc `json:"ancestors"`
}

// Proc is a process in a pane.
type Proc struct {
	PID   int    `json:"pid"`
	Cwd   string `json:"cwd"`
	Argv0 string `json:"argv0"`
}

// Cwd is the pane's folder: its foreground process's, else its shell's.
func (p Process) Cwd() string {
	if p.Foreground != nil && p.Foreground.Cwd != "" {
		return p.Foreground.Cwd
	}
	if len(p.Ancestors) > 0 {
		return p.Ancestors[0].Cwd
	}
	return ""
}

// PaneProcess asks a pane what it's running. ok is false if it can't answer.
func (r *Rex) PaneProcess(sid, bid string) (Process, bool) {
	var p Process
	if r.sock != nil {
		return p, r.block(sid, bid, "process", &p)
	}
	return p, r.call(&p, false, "block", "call", "-s", sid, "-b", bid, "process", "{}")
}

// A Status is a state a program in a pane reported (working, blocked,
// idle, done, ...), and when.
type Status struct {
	State     string `json:"state"`
	UpdatedAt string `json:"updated_at"`
}

// ProgramStatus lists the states the programs in a pane reported.
func (r *Rex) ProgramStatus(sid, bid string) ([]Status, bool) {
	var v struct {
		Records *[]Status `json:"records"`
	}
	var ok bool
	if r.sock != nil {
		ok = r.block(sid, bid, "program_status", &v)
	} else {
		ok = r.call(&v, false, "block", "call", "-s", sid, "-b", bid, "program_status", "{}")
	}
	if !ok || v.Records == nil {
		return nil, false
	}
	return *v.Records, true
}

// InstanceID is the running server's instance id, or "" if rex can't say.
func (r *Rex) InstanceID() string {
	var v struct {
		InstanceID string `json:"instance_id"`
	}
	if r.sock != nil {
		r.api("server.status", struct{}{}, &v)
	} else {
		r.call(&v, false, "whoami", "--json")
	}
	return v.InstanceID // "" if it's missing or not a string
}

// NewWindow opens a tab in a session, running command in dir, and returns
// its id. Rex's errors are shown.
func (r *Rex) NewWindow(sid, label, dir string, command []string) (wid string, ok bool) {
	var v struct {
		WindowID string `json:"window_id"`
	}
	args := append([]string{"window", "new", "-s", sid, label, "-c", dir, "--json", "--"}, command...)
	ok = r.call(&v, true, args...) && v.WindowID != ""
	return v.WindowID, ok
}

// NewSession opens a session with one tab, running command in dir, and
// returns their ids. Rex's errors are shown.
func (r *Rex) NewSession(label, windowLabel, dir string, command []string) (sid, wid string, ok bool) {
	var v struct {
		SessionID      string `json:"session_id"`
		InitialWindows []struct {
			WindowID string `json:"window_id"`
		} `json:"initial_windows"`
	}
	args := append([]string{"new", label, "--window", windowLabel, "-c", dir, "--json", "--"}, command...)
	if !r.call(&v, true, args...) || v.SessionID == "" || len(v.InitialWindows) == 0 || v.InitialWindows[0].WindowID == "" {
		return v.SessionID, "", false
	}
	return v.SessionID, v.InitialWindows[0].WindowID, true
}

func (r *Rex) quiet(args ...string) bool { _, ok := r.Run(false, args...); return ok }

// RenameSession relabels a session.
func (r *Rex) RenameSession(sid, label string) bool {
	if r.sock != nil {
		return r.api("session.set_label", map[string]string{"session_id": sid, "label": label}, nil)
	}
	return r.quiet("session", "rename", sid, label)
}

// RenameWindow relabels a tab.
func (r *Rex) RenameWindow(sid, wid, label string) bool {
	if r.sock != nil {
		return r.api("session.set_window_label", map[string]string{"session_id": sid, "window_id": wid, "label": label}, nil)
	}
	return r.quiet("window", "rename", "-s", sid, wid, label)
}

// CloseWindow closes a tab.
func (r *Rex) CloseWindow(sid, wid string) bool { return r.quiet("window", "close", "-s", sid, wid) }

// KillSession closes a session and everything in it.
func (r *Rex) KillSession(sid string) bool {
	if r.sock != nil {
		return r.api("session.destroy", map[string]string{"session_id": sid}, nil)
	}
	return r.quiet("kill", sid)
}

// Send types text into a pane.
func (r *Rex) Send(sid, bid, text string) bool {
	return r.quiet("send", "-s", sid, "-b", bid, "--", text)
}

// Select switches the app to a tab. It needs Remote Control.
func (r *Rex) Select(sid, wid string) bool {
	return r.quiet("do", "session.select", "session_id="+sid, "window_id="+wid)
}

// A NewLayer is a floating pane to open over a tab.
type NewLayer struct {
	WindowID string    `json:"window_id"`
	Bounds   []float64 `json:"bounds"`
	Focus    bool      `json:"focus,omitempty"`
	Layout   struct {
		Block struct {
			Flavor  string `json:"flavor"`
			Label   string `json:"label"`
			Options struct {
				Cwd     string   `json:"cwd,omitempty"`
				Command []string `json:"command"`
			} `json:"options"`
		} `json:"block"`
	} `json:"layout"`
}

// Shell is a pane running command, labeled label, in dir if it isn't "".
func Shell(wid string, bounds []float64, label, dir string, command []string) NewLayer {
	var l NewLayer
	l.WindowID, l.Bounds = wid, bounds
	b := &l.Layout.Block
	b.Flavor, b.Label = "com.superlogical.terminal.shell", label
	b.Options.Cwd, b.Options.Command = dir, command
	return l
}

// OpenLayer opens a floating pane and returns its layer's id, "" if Rex
// didn't say. ok is false if it wasn't opened. Rex's errors are shown.
func (r *Rex) OpenLayer(sid string, l NewLayer) (layer string, ok bool) {
	var v struct {
		LayerID string `json:"layer_id"`
	}
	if r.sock != nil {
		var out json.RawMessage
		if !r.api("session.new_layer", withSession(sid, l), &out) {
			return "", false
		}
		_ = json.Unmarshal(out, &v) // the pane is open either way; only its id can be missing
		return v.LayerID, true
	}
	out, ok := r.Run(true, "api", "call", "-s", sid, "session.new_layer", Compact(l))
	if !ok {
		return "", false
	}
	_ = json.Unmarshal(out, &v) // the pane is open either way; only its id can be missing
	return v.LayerID, true
}

// withSession is a method's arguments v, an object, with session_id added.
func withSession(sid string, v any) map[string]any {
	var m map[string]any
	_ = json.Unmarshal([]byte(Compact(v)), &m) // v is one of the structs above, which always encode
	m["session_id"] = sid
	return m
}

// Minimize minimizes a floating pane. Rex's errors are shown.
func (r *Rex) Minimize(sid, layer string) bool {
	if r.sock != nil {
		return r.api("session.set_layer_state", map[string]string{"session_id": sid, "layer_id": layer, "state": "minimized"}, nil)
	}
	_, ok := r.Run(true, "api", "call", "-s", sid, "session.set_layer_state",
		Compact(map[string]string{"layer_id": layer, "state": "minimized"}))
	return ok
}

// Compact is v as compact JSON, for rex API arguments. v is one of the
// structs and maps above, which always encode.
func Compact(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimRight(b.String(), "\n")
}

// ResumeCommand reads only the requested pane. A report may contain
// sensitive arguments. Never log it or use it as a command to execute.
func (r *Rex) ResumeCommand(sid, bid, dir string) []string {
	var v struct {
		Records []struct {
			Command []string
			Cwd     string
		}
	}
	var ok bool
	if r.sock != nil {
		ok = r.block(sid, bid, "program_resume_records", &v)
	} else {
		ok = r.call(&v, false, "block", "call", "-s", sid, "-b", bid, "program_resume_records", "{}")
	}
	if ok && len(v.Records) == 1 && v.Records[0].Cwd == dir {
		return v.Records[0].Command
	}
	return nil
}
