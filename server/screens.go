package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/oversire/cli/wire"
)

// Screen is a client of /v1/connect or /v1/stream that told what it can show (notice.json ClientState).
type Screen struct {
	ID             uint64
	Caller         Caller
	Notices, Links bool
	InputAt        time.Time // the last input of the user
	Stream         bool      // a page on /v1/stream: it takes no status light
}

// Screens gives the clients that sent their state, the best first: a shim or an app before a page, then the
// latest input.
func (s *Server) Screens() []Screen {
	s.mu.Lock()
	var out []Screen
	for c := range s.clients {
		if c.screen != nil {
			out = append(out, *c.screen)
		}
	}
	s.mu.Unlock()
	page := map[bool]int{true: 1}
	slices.SortFunc(out, func(a, b Screen) int {
		return cmp.Or(cmp.Compare(page[a.Caller.IsWeb()], page[b.Caller.IsWeb()]), b.InputAt.Compare(a.InputAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// SendScreen sends msg to one client. False: it is gone, or its buffer is full.
func (s *Server) SendScreen(id uint64, msg any) bool {
	b, err := json.Marshal(msg)
	if err != nil {
		s.Log.Error("notify", "err", err)
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		if c.screen != nil && c.screen.ID == id {
			return c.send(b)
		}
	}
	return false
}

// OnScreen adds fn, which runs after a client sent its state. fn must not block.
func (s *Server) OnScreen(fn func(Screen)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onScreen = append(s.onScreen, fn)
}

// clientState keeps the state of a client. A daemon and a paired CLI show nothing.
func (s *Server) clientState(c *client, data []byte) {
	var state wire.ClientState
	if c.caller.IsDaemon() || c.caller.IsCLI() || json.Unmarshal(data, &state) != nil || state.Type != wire.FrameClient {
		return
	}
	s.mu.Lock()
	screen := Screen{ID: c.id, Caller: c.caller, Notices: state.Notices, Links: state.Links, Stream: c.stream != nil,
		InputAt: s.now().Add(-time.Duration(max(0, state.Idle)) * time.Second)}
	c.screen = &screen
	fns := slices.Clone(s.onScreen)
	s.mu.Unlock()
	for _, fn := range fns {
		fn(screen)
	}
}

type personKey struct{}

// Do runs a request on the routes of this daemon as a person at this machine, who asks for the caller by.
// A HostOnly route runs only when by is on loopback. It gives the status and the body of the answer.
func (s *Server) Do(ctx context.Context, by Caller, method, path string, body []byte) (int, []byte) {
	person := Caller{Loopback: true, Name: by.Name, Machine: by.Machine}
	if by.IsWeb() {
		person.Kind, person.Access = string(wire.DeviceWeb), wire.WebFull
	}
	req, err := http.NewRequestWithContext(context.WithValue(ctx, personKey{}, person), method, path, bytes.NewReader(body))
	if err != nil {
		return http.StatusBadRequest, nil
	}
	req.Header.Set("Content-Type", "application/json")
	a := &answer{head: http.Header{}, status: http.StatusOK}
	_, pattern := s.loopMux.Handler(req)
	s.mu.Lock()
	host := slices.ContainsFunc(s.routes, func(r Route) bool { return r.Pattern == pattern && r.Access == HostOnly })
	s.mu.Unlock()
	if host && !by.Loopback {
		WriteError(a, http.StatusForbidden, "This button runs only on the home machine.")
	} else {
		s.loopMux.ServeHTTP(a, req)
	}
	out, _ := io.ReadAll(&a.body)
	return a.status, out
}

// answer keeps the answer of a request of Do.
type answer struct {
	head   http.Header
	body   bytes.Buffer
	status int
}

func (a *answer) Header() http.Header         { return a.head }
func (a *answer) WriteHeader(status int)      { a.status = status }
func (a *answer) Write(b []byte) (int, error) { return a.body.Write(b) }
