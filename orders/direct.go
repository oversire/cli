package orders

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxOrderBody = 1 << 20
	// answerWait is the expiry of a question answer, the same as on the hub.
	answerWait = 60 * time.Minute
)

// Direct takes work orders from the apps of the group and from the daemon of home, without the hub.
// The results and the session states go to the WebSocket clients as runner.json frames.
type Direct struct {
	Log *slog.Logger

	runner *Runner
	notify func(any)
	clock  func() time.Time
	home   func() string // the machine of the home daemon; empty: no group

	mu       sync.Mutex
	states   map[string]wire.State // the orders that run now: queued, then acked
	sessions map[string]wire.RunnerSession
	wg       sync.WaitGroup
}

// OrderState is the answer of GET /v1/orders/{id}.
type OrderState struct {
	State  wire.State            `json:"state"`
	Result *wire.WorkOrderResult `json:"result,omitempty"`
}

// Accepted is the answer of POST /v1/orders for a new order.
type Accepted struct {
	Order wire.WorkOrder `json:"order"`
}

// PermissionBody is the body of POST /v1/runner-sessions/{id}/permission.
type PermissionBody struct {
	Permission *string `json:"permission"`
	Allow      *bool   `json:"allow"`
}

func NewDirect(runner *Runner, notify func(any), clock func() time.Time, home func() string) *Direct {
	return &Direct{Log: slog.Default(), runner: runner, notify: notify, clock: clock, home: home,
		states: map[string]wire.State{}, sessions: map[string]wire.RunnerSession{}}
}

func (d *Direct) Routes() []server.Route {
	return []server.Route{
		{Pattern: "POST /v1/orders", Access: server.Member, Handle: d.post},
		{Pattern: "GET /v1/orders/{id}", Access: server.Member, Handle: d.get},
		{Pattern: "POST /v1/runner-sessions/{id}/permission", Access: server.Member, Handle: d.permission},
		{Pattern: "POST /v1/runner-sessions/{id}/answer", Access: server.Member, Handle: d.answer},
	}
}

// Report keeps the session for the answer routes and sends it as a session frame. It does not block.
func (d *Direct) Report(s wire.RunnerSession) {
	d.mu.Lock()
	if s.State.Ended() {
		delete(d.sessions, s.ID)
	} else {
		d.sessions[s.ID] = s
	}
	d.mu.Unlock()
	d.send(wire.Session{Session: s})
}

// Wait returns after the started orders end.
func (d *Direct) Wait() { d.wg.Wait() }

func (d *Direct) post(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxOrderBody))
	if err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	var o wire.WorkOrder
	if err := json.Unmarshal(body, &o); err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !readOnly(o.Payload) && !d.ordersFrom(w, r) {
		return
	}
	if l, ok := o.Payload.(wire.LaunchRequest); ok {
		if err := l.CheckEnv(); err != nil {
			server.WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if res, ok := d.runner.Result(o.ID); ok {
		d.send(res)
		server.WriteJSON(w, http.StatusOK, OrderState{State: wire.State(res.State), Result: res.Result})
		return
	}
	d.start(o, r)
	server.WriteJSON(w, http.StatusAccepted, Accepted{Order: o})
}

func (d *Direct) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if res, ok := d.runner.Result(id); ok {
		server.WriteJSON(w, http.StatusOK, OrderState{State: wire.State(res.State), Result: res.Result})
		return
	}
	d.mu.Lock()
	st, ok := d.states[id]
	d.mu.Unlock()
	if !ok {
		server.WriteError(w, http.StatusNotFound, "not found")
		return
	}
	server.WriteJSON(w, http.StatusOK, OrderState{State: st})
}

// permission answers the pending permission prompt of a session with a sessionSend order.
func (d *Direct) permission(w http.ResponseWriter, r *http.Request) {
	if !d.ordersFrom(w, r) {
		return
	}
	var b PermissionBody
	if err := json.NewDecoder(io.LimitReader(r.Body, maxOrderBody)).Decode(&b); err != nil || b.Permission == nil || b.Allow == nil {
		server.WriteError(w, http.StatusBadRequest, "body must be {permission, allow}")
		return
	}
	now := d.clock()
	d.mu.Lock()
	s, ok := d.sessions[r.PathValue("id")]
	switch {
	case !ok:
		d.mu.Unlock()
		server.WriteError(w, http.StatusNotFound, "not found")
		return
	case s.Permission == nil || s.Permission.ID != *b.Permission || s.State != wire.SessionWaitingPermission:
		d.mu.Unlock()
		server.WriteError(w, http.StatusConflict, "no such prompt is pending")
		return
	case !s.Permission.ExpiresAt.After(now):
		d.mu.Unlock()
		server.WriteError(w, http.StatusGone, "the prompt has expired")
		return
	}
	o := d.sendOrder(s, now, s.Permission.ExpiresAt, wire.SendPayload{Session: s.Session,
		Permission: &wire.PermissionAnswer{ID: s.Permission.ID, Allow: *b.Allow}})
	s.Permission = nil
	d.answered(s, now)
	d.mu.Unlock()
	d.send(wire.Session{Session: s})
	d.start(o, r)
	server.WriteJSON(w, http.StatusOK, o)
}

// answer answers the open question of a session with a sessionSend order.
func (d *Direct) answer(w http.ResponseWriter, r *http.Request) {
	if !d.ordersFrom(w, r) {
		return
	}
	var a wire.QuestionAnswer
	err := server.ReadJSON(r, maxOrderBody, &a)
	if err != nil || a.ID == "" || a.Items == nil {
		server.WriteError(w, http.StatusBadRequest, "body must be a RunnerAnswer {id, items, note?}")
		return
	}
	now := d.clock()
	d.mu.Lock()
	s, ok := d.sessions[r.PathValue("id")]
	switch {
	case !ok:
		d.mu.Unlock()
		server.WriteError(w, http.StatusNotFound, "not found")
		return
	case s.Question == nil || s.Question.ID != a.ID:
		d.mu.Unlock()
		server.WriteError(w, http.StatusConflict, "no such question is open")
		return
	}
	o := d.sendOrder(s, now, now.Add(answerWait), wire.SendPayload{Session: s.Session, Answer: &a})
	s.Question = nil
	d.answered(s, now)
	d.mu.Unlock()
	d.send(wire.Session{Session: s})
	d.start(o, r)
	server.WriteJSON(w, http.StatusOK, o)
}

// answered sets the session to working until the next report. The caller holds mu.
func (d *Direct) answered(s wire.RunnerSession, now time.Time) {
	s.State, s.UpdatedAt = wire.SessionWorking, now
	d.sessions[s.ID] = s
}

func (d *Direct) sendOrder(s wire.RunnerSession, now, expires time.Time, p wire.SendPayload) wire.WorkOrder {
	return wire.WorkOrder{ID: "wo-" + wire.RandomHex(4), Runner: s.Runner, Runtime: s.Session.Workspace.Account.Provider,
		Suggestion: s.Order, CreatedAt: now, ExpiresAt: expires, State: wire.StateQueued, Payload: p}
}

// ordersFrom refuses a daemon credential: daemons do not order each other, except to read (readOnly). The daemon of
// home gives orders: it starts the sessions.
func (d *Direct) ordersFrom(w http.ResponseWriter, r *http.Request) bool {
	if c, _ := server.CallerFrom(r.Context()); c.IsDaemon() && !d.fromHome(c) {
		server.WriteError(w, http.StatusForbidden, "only an app gives orders")
		return false
	}
	return true
}

func (d *Direct) fromHome(c server.Caller) bool { return c.IsDaemon() && c.Machine == d.home() }

// start runs o in the background unless it runs already. The order outlives the request r and keeps its trace.
// The caller goes with the order: an order from loopback, from an app of the group or from home skips the allow list.
func (d *Direct) start(o wire.WorkOrder, r *http.Request) {
	c, ok := server.CallerFrom(r.Context())
	caller := c.Name
	if c.Loopback {
		caller = "loopback"
	}
	d.mu.Lock()
	if _, ok := d.states[o.ID]; ok {
		d.mu.Unlock()
		return
	}
	d.states[o.ID] = wire.StateQueued
	d.mu.Unlock()
	ctx, line := obs.Unit(obs.WithLogger(context.WithoutCancel(r.Context()), d.Log), "order", string(o.Payload.Op()))
	line.Add(slog.String("order", o.ID), slog.String("runtime", o.Runtime), slog.String("via", "direct"),
		slog.String("caller", caller), slog.String("id", r.Header.Get(server.RequestID)))
	if l, ok := o.Payload.(wire.LaunchRequest); ok && l.Key != "" {
		line.Add(slog.String("key", l.Key))
	}
	switch {
	case d.fromHome(c):
		// The order of home is an order that the daemon gives itself.
		ctx = server.WithCaller(ctx, self)
	case ok:
		ctx = server.WithCaller(ctx, c)
	}
	d.wg.Go(func() {
		defer func() {
			d.mu.Lock()
			delete(d.states, o.ID)
			d.mu.Unlock()
		}()
		accepted := false
		res, out := d.runner.Run(ctx, o, Hooks{Accepted: func() {
			accepted = true
			d.mu.Lock()
			d.states[o.ID] = wire.StateAcked
			d.mu.Unlock()
			d.send(wire.Ack{Order: o.ID})
		}})
		var failed error
		switch {
		case out == Busy:
			line.Add(slog.Bool("busy", true))
			line.End(nil)
			return
		case out != Ran: // a result of an earlier run
		case res.State == wire.ResultExpired:
			line.Add(slog.Bool("expired", true))
		case res.State == wire.ResultFailed:
			// An order that failed before the runtime started is refused.
			line.Add(slog.Bool("started", accepted))
			failed = errors.New(res.Result.Error)
		}
		line.End(failed)
		d.send(res)
		d.runner.MarkSent(o.ID)
	})
}

func (d *Direct) send(m wire.Message) {
	b, err := wire.Encode(m)
	if err != nil {
		d.Log.Error("direct frame", "err", err)
		return
	}
	d.notify(json.RawMessage(b))
}
