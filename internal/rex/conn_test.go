package rex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// waitFor is true once cond is, within 2 seconds.
func waitFor(cond func() bool) bool {
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// A server that answers without upgrading is no Rex, and each try's
// connection is closed: retrying never piles them up.
func TestDialClosesWhatDoesntUpgrade(t *testing.T) {
	s := newStandIn(t)
	s.plain = true
	for range 3 {
		if _, answer := Dial(); answer != NotRex {
			t.Fatalf("Dial = %v; want NotRex", answer)
		}
	}
	if !waitFor(func() bool { return s.open() == 0 }) {
		t.Errorf("%d connections left open", s.open())
	}
}

// Dialing trades hello for the server's welcome; a server that welcomes
// with another protocol isn't Rex, and no server at all is NoServer.
func TestDialHello(t *testing.T) {
	s := newStandIn(t)
	c, answer := Dial()
	if answer != Answered || c == nil {
		t.Fatalf("Dial = %v", answer)
	}
	c.Close()
	s.setWelcome(`{"type":"welcome","protocol":"rex.control.v2"}`)
	if _, answer := Dial(); answer != NotRex {
		t.Errorf("another protocol: Dial = %v; want NotRex", answer)
	}
	s.setWelcome(`{"type":"error"}`)
	if _, answer := Dial(); answer != NotRex {
		t.Errorf("no welcome: Dial = %v; want NotRex", answer)
	}
	t.Setenv("REX_SERVER", "unix://"+s.path+".none")
	if _, answer := Dial(); answer != NoServer {
		t.Errorf("no socket: Dial = %v; want NoServer", answer)
	}
}

// read is the next request on ws.
func read(ctx context.Context, ws *websocket.Conn) (id, method string) {
	_, msg, err := ws.Read(ctx)
	if err != nil {
		return "", ""
	}
	var r struct{ ID, Method string }
	json.Unmarshal(msg, &r)
	return r.ID, r.Method
}

// Each answer reaches the call it answers, in whatever order they come.
func TestCallsGetTheirOwnAnswers(t *testing.T) {
	s := newStandIn(t)
	s.session = func(ctx context.Context, ws *websocket.Conn) {
		id1, m1 := read(ctx, ws)
		id2, m2 := read(ctx, ws)
		s.answerWith(ctx, ws, id2, map[string]string{"method": m2})
		s.answerWith(ctx, ws, id1, map[string]string{"method": m1})
		read(ctx, ws) // until the client closes
	}
	c, answer := Dial()
	if answer != Answered {
		t.Fatalf("Dial = %v", answer)
	}
	defer c.Close()
	var wg sync.WaitGroup
	got := make([]string, 2)
	for i, m := range []string{"first", "second"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var v struct{ Method string }
			if c.Call(m, struct{}{}, &v) {
				got[i] = v.Method
			}
		}()
		time.Sleep(50 * time.Millisecond) // first is sent first
	}
	wg.Wait()
	if got[0] != "first" || got[1] != "second" {
		t.Errorf("answers %q", got)
	}
}

// A call the server never answers fails after callTimeout, and the
// connection stays usable.
func TestCallTimesOut(t *testing.T) {
	old := callTimeout
	callTimeout = 200 * time.Millisecond
	t.Cleanup(func() { callTimeout = old })
	s := newStandIn(t)
	s.session = func(ctx context.Context, ws *websocket.Conn) {
		read(ctx, ws) // never answered
		id, m := read(ctx, ws)
		s.answerWith(ctx, ws, id, map[string]string{"method": m})
		read(ctx, ws)
	}
	c, _ := Dial()
	defer c.Close()
	start := time.Now()
	if c.Call("silent", struct{}{}, nil) {
		t.Error("an unanswered call succeeded")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the call took %v", d)
	}
	var v struct{ Method string }
	if !c.Call("next", struct{}{}, &v) || v.Method != "next" {
		t.Errorf("the next call: %+v", v)
	}
}

// When the server ends the connection, a waiting call fails at once, Done
// is closed, and so is Events; later calls fail too.
func TestConnectionEnd(t *testing.T) {
	s := newStandIn(t)
	s.session = func(ctx context.Context, ws *websocket.Conn) { read(ctx, ws) } // then hangs up
	c, answer := Follow(nil)
	if answer != Answered {
		t.Fatalf("Follow = %v", answer)
	}
	if c.Call("anything", struct{}{}, nil) {
		t.Error("a call the server hung up on succeeded")
	}
	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("Done wasn't closed")
	}
	if _, open := <-c.Events; open {
		t.Error("Events wasn't closed")
	}
	if c.Call("after", struct{}{}, nil) {
		t.Error("a call after the end succeeded")
	}
}

// Events arrive decoded and in order. A malformed one is skipped and
// reported once per type; types rex-board doesn't follow are skipped
// quietly.
func TestFollowEvents(t *testing.T) {
	s := newStandIn(t)
	var lines [][]byte
	sc := bufio.NewScanner(bytes.NewReader(fixture(t, "events.jsonl")))
	for sc.Scan() {
		lines = append(lines, append([]byte(nil), sc.Bytes()...))
	}
	bad := edit(t, lines[6], "payload.payload.event.payload.window_id", drop) // window_label_changed
	unknown := edit(t, lines[3], "payload.payload.event.type", "window_created")
	send := append([][]byte{bad, unknown, bad}, lines...)
	s.session = func(ctx context.Context, ws *websocket.Conn) {
		for _, l := range send {
			if ws.Write(ctx, websocket.MessageText, l) != nil {
				return
			}
		}
		read(ctx, ws)
	}
	var mu sync.Mutex
	var told []string
	c, answer := Follow(func(typ string) { mu.Lock(); told = append(told, typ); mu.Unlock() })
	if answer != Answered {
		t.Fatalf("Follow = %v", answer)
	}
	defer c.Close()
	var got []string
	for len(got) < len(lines) {
		select {
		case e := <-c.Events:
			got = append(got, e.Type)
			if e.Type == "program_status_changed" && (e.Status.State != "done" || e.Block == "") {
				t.Errorf("status event %+v", e)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("got %q, then nothing", got)
		}
	}
	want := []string{"session_created", "session_destroyed", "event_dropped", "window_closed", "session_view_changed",
		"session_label_changed", "window_label_changed", "program_status_changed"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("events %q; want %q", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0] != "window_label_changed" {
		t.Errorf("malformed events reported: %q", told)
	}
}
