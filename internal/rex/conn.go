package rex

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// A Conn is a control connection to the Rex server over its socket: method
// calls, and the server's events if asked for. The protocol is the one the
// server documents at /llms.txt: one WebSocket (subprotocol rex.control.v1)
// carrying a JSON object per message. Dialing never starts a server.
type Conn struct {
	ws   *websocket.Conn
	mu   sync.Mutex
	next int
	wait map[string]chan reply
	done chan struct{} // closed when the connection ends

	// Events delivers the server's events, in order, on a connection made
	// with Follow; it's closed after the last one, once the connection ends.
	Events  <-chan Event
	events  chan Event       // the reader's side, nil if nobody listens
	invalid func(typ string) // told of the first malformed event of each type
	bad     map[string]bool  // the types told of
}

type reply struct {
	payload json.RawMessage
	ok      bool
}

// An Event is one of the server's events that rex-board follows, checked
// and decoded: window_closed, session_created, session_destroyed,
// session_view_changed, session_label_changed, window_label_changed,
// event_dropped, and a terminal's program_status_changed. Type is the
// event's name, and the other fields are the ones its type has.
type Event struct {
	Type     string
	Session  string // the session it's about; "" for an event_dropped about the whole server
	Window   string // window_label_changed
	Label    string // session_label_changed
	Revision int64  // session_view_changed
	Block    string // program_status_changed
	Status   Status // program_status_changed
}

// An Answer is how dialing the server went.
type Answer int

const (
	Answered Answer = iota
	NoServer        // nothing answers on the socket
	NotRex          // something answers, but not with the protocol this client speaks
)

// apiRevision is the revision of the API this client was written for.
const apiRevision = 24

// SocketPath is the server's socket, found as the rex CLI finds it: from
// REX_SERVER (unix://PATH, as Rex sets it in its terminals), else the local
// server's default. "" if REX_SERVER names a server that isn't a local
// socket.
func SocketPath() string {
	s := os.Getenv("REX_SERVER")
	if s == "" {
		return os.Getenv("HOME") + "/Library/Application Support/rex/server.sock"
	}
	if p, ok := strings.CutPrefix(s, "unix://"); ok {
		if u, err := url.PathUnescape(p); err == nil {
			return u
		}
	}
	if strings.HasPrefix(s, "/") {
		return s
	}
	return ""
}

// Dial connects to the server, to call methods on every session. The
// connection is nil unless the server Answered.
func Dial() (*Conn, Answer) { return dial(false, nil) }

// Follow connects to the server as Dial does, and follows every server
// event (session.attach_all with scope "all") on Events. An event of a type
// it follows that is malformed is skipped; invalid, called from the reader,
// is told the first time each type is.
func Follow(invalid func(typ string)) (*Conn, Answer) { return dial(true, invalid) }

func dial(events bool, invalid func(string)) (*Conn, Answer) {
	path := SocketPath()
	if path == "" {
		return nil, NoServer
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reached := false // the socket took the connection: whatever fails after is a server that isn't Rex
	// No keep-alives: a server that answers without upgrading would leave
	// the connection idle in this transport, open for good.
	unix := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
		reached = reached || err == nil
		return c, err
	}}
	ws, _, err := websocket.Dial(ctx, "ws://localhost/api/control", &websocket.DialOptions{
		HTTPClient:   &http.Client{Transport: unix},
		Subprotocols: []string{"rex.control.v1"},
	})
	if err != nil {
		if reached {
			return nil, NotRex
		}
		return nil, NoServer
	}
	ws.SetReadLimit(maxMessage)
	c := &Conn{ws: ws, wait: map[string]chan reply{}, done: make(chan struct{}), invalid: invalid, bad: map[string]bool{}}
	if ws.Subprotocol() != "rex.control.v1" || !c.hello(ctx) {
		ws.CloseNow()
		return nil, NotRex
	}
	if events {
		out := make(chan Event)
		c.events = make(chan Event)
		c.Events = out
		go queue(c.events, out)
	}
	go c.read()
	scope := "session"
	if events {
		scope = "all"
	}
	if !c.Call("session.attach_all", map[string]string{"event_scope": scope}, nil) {
		c.Close()
		return nil, NotRex
	}
	return c, Answered
}

// maxMessage is the largest message read: the server sends at most 1 MiB.
const maxMessage = 1 << 20

// hello trades hello for the server's welcome.
func (c *Conn) hello(ctx context.Context) bool {
	hello, _ := json.Marshal(map[string]any{
		"type": "hello", "api_revision": apiRevision,
		"client": map[string]string{"kind": "other", "name": "rex-board"},
	})
	if c.ws.Write(ctx, websocket.MessageText, hello) != nil {
		return false
	}
	_, msg, err := c.ws.Read(ctx)
	if err != nil {
		return false
	}
	var w struct{ Type, Protocol string }
	return json.Unmarshal(msg, &w) == nil && w.Type == "welcome" && w.Protocol == "rex.control.v1"
}

// queue passes events from in to out in order, holding any number of them,
// so the reader never waits on the listener: responses arrive on the same
// connection.
func queue(in <-chan Event, out chan<- Event) {
	var q []Event
	for {
		var send chan<- Event
		var first Event
		if len(q) > 0 {
			send, first = out, q[0]
		}
		select {
		case e, ok := <-in:
			if !ok {
				for _, e := range q {
					out <- e
				}
				close(out)
				return
			}
			q = append(q, e)
		case send <- first:
			q = q[1:]
		}
	}
}

// read hands each response to its caller and each event to the listener,
// until the connection ends.
func (c *Conn) read() {
	defer func() {
		c.mu.Lock()
		close(c.done)
		for id, ch := range c.wait {
			ch <- reply{}
			delete(c.wait, id)
		}
		c.mu.Unlock()
		if c.events != nil {
			close(c.events)
		}
		c.ws.CloseNow()
	}()
	for {
		_, msg, err := c.ws.Read(context.Background())
		if err != nil {
			return
		}
		var m struct {
			Type    string
			ID      string
			Payload json.RawMessage
			Error   json.RawMessage
		}
		if json.Unmarshal(msg, &m) != nil {
			continue
		}
		switch m.Type {
		case "response":
			c.mu.Lock()
			ch := c.wait[m.ID]
			delete(c.wait, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- reply{m.Payload, len(m.Error) == 0 || string(m.Error) == "null"}
			}
		case "event":
			if c.events == nil {
				continue
			}
			switch e, outcome := parseEvent(m.Payload); outcome {
			case eventOK:
				c.events <- e
			case eventInvalid:
				if !c.bad[e.Type] {
					c.bad[e.Type] = true
					if c.invalid != nil {
						c.invalid(e.Type)
					}
				}
			}
		}
	}
}

// Call calls a server method and decodes its result into out, unless out
// is nil. ok is false if the call failed, the connection ended first, the
// server took over callTimeout, or the result isn't of out's shape.
func (c *Conn) Call(method string, payload, out any) bool {
	body, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	c.mu.Lock()
	select {
	case <-c.done:
		c.mu.Unlock()
		return false
	default:
	}
	c.next++
	id := strconv.Itoa(c.next)
	ch := make(chan reply, 1)
	c.wait[id] = ch
	c.mu.Unlock()
	req, _ := json.Marshal(map[string]any{"type": "request", "id": id, "method": method, "payload": json.RawMessage(body)})
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	if c.ws.Write(ctx, websocket.MessageText, req) != nil {
		c.Close()
		return false
	}
	select {
	case r := <-ch:
		return r.ok && (out == nil || json.Unmarshal(r.payload, out) == nil)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.wait, id)
		c.mu.Unlock()
		return false
	}
}

// callTimeout is how long a call waits for its answer. Tests shorten it.
var callTimeout = 10 * time.Second

// Done is closed when the connection has ended.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Close ends the connection with a close frame, which ends the client on
// the server at once.
func (c *Conn) Close() { c.ws.Close(websocket.StatusNormalClosure, "") }
