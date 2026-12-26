package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
)

const (
	maxClaimBody = 64 << 10
	maxOrderBody = 1 << 20
	// answerWait is the expiry of a question answer, the same as on the hub.
	answerWait = 60 * time.Minute
)

// DirectOrders takes work orders from the apps of the group and from the daemon of home, without the hub.
type DirectOrders struct {
	Log *slog.Logger

	runner *orders.Runner
	clock  func() time.Time
	home   func() string // the machine of the home daemon; empty: no group

	mu       sync.Mutex
	states   map[string]orders.State // the orders that run now: queued, then acked
	sessions map[string]session.RunnerSession
	wg       sync.WaitGroup
}

// acceptedOrder is the answer of POST /v1/orders for a new order.
type acceptedOrder struct {
	Order orders.WorkOrder `json:"order"`
}

// permissionBody is the body of POST /v1/runner-sessions/{id}/permission.
type permissionBody struct {
	Permission *string `json:"permission"`
	Allow      *bool   `json:"allow"`
}

func NewDirectOrders(runner *orders.Runner, clock func() time.Time, home func() string) *DirectOrders {
	return &DirectOrders{Log: slog.Default(), runner: runner, clock: clock, home: home,
		states: map[string]orders.State{}, sessions: map[string]session.RunnerSession{}}
}

// Routes gives the routes of the direct orders.
func (d *DirectOrders) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/orders", Access: Member, Handle: d.post},
		{Pattern: "GET /v1/orders/{id}", Access: Member, Handle: d.get},
		{Pattern: "POST /v1/runner-sessions/{id}/permission", Access: Member, Handle: d.permission},
		{Pattern: "POST /v1/runner-sessions/{id}/answer", Access: Member, Handle: d.answer},
	}
}

// Report keeps the session for the answer routes. It does not block.
func (d *DirectOrders) Report(s session.RunnerSession) {
	d.mu.Lock()
	if s.State.Ended() {
		delete(d.sessions, s.ID)
	} else {
		d.sessions[s.ID] = s
	}
	d.mu.Unlock()
}

// Wait returns after the started orders end.
func (d *DirectOrders) Wait() { d.wg.Wait() }

func (d *DirectOrders) post(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxOrderBody))
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	var o orders.WorkOrder
	if err := json.Unmarshal(body, &o); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !orders.ReadOnly(o.Payload) && !d.ordersFrom(w, r) {
		return
	}
	if l, ok := o.Payload.(session.LaunchRequest); ok {
		if err := l.CheckEnv(); err != nil {
			WriteError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if res, ok := d.runner.Result(o.ID); ok {
		WriteJSON(w, http.StatusOK, orders.OrderState{State: orders.State(res.State), Result: res.Result})
		return
	}
	d.start(o, r)
	WriteJSON(w, http.StatusAccepted, acceptedOrder{Order: o})
}

func (d *DirectOrders) get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if res, ok := d.runner.Result(id); ok {
		WriteJSON(w, http.StatusOK, orders.OrderState{State: orders.State(res.State), Result: res.Result})
		return
	}
	d.mu.Lock()
	st, ok := d.states[id]
	d.mu.Unlock()
	if !ok {
		WriteError(w, http.StatusNotFound, "not found")
		return
	}
	WriteJSON(w, http.StatusOK, orders.OrderState{State: st})
}

// permission answers the pending permission prompt of a session with a sessionSend order.
func (d *DirectOrders) permission(w http.ResponseWriter, r *http.Request) {
	if !d.ordersFrom(w, r) {
		return
	}
	var b permissionBody
	if err := json.NewDecoder(io.LimitReader(r.Body, maxOrderBody)).Decode(&b); err != nil || b.Permission == nil || b.Allow == nil {
		WriteError(w, http.StatusBadRequest, "body must be {permission, allow}")
		return
	}
	now := d.clock()
	d.mu.Lock()
	s, ok := d.sessions[r.PathValue("id")]
	switch {
	case !ok:
		d.mu.Unlock()
		WriteError(w, http.StatusNotFound, "not found")
		return
	case s.Permission == nil || s.Permission.ID != *b.Permission || s.State != session.SessionWaitingPermission:
		d.mu.Unlock()
		WriteError(w, http.StatusConflict, "no such prompt is pending")
		return
	case !s.Permission.ExpiresAt.After(now):
		d.mu.Unlock()
		WriteError(w, http.StatusGone, "the prompt has expired")
		return
	}
	o := d.sendOrder(s, now, s.Permission.ExpiresAt, session.SendPayload{Session: s.Session,
		Permission: &session.PermissionAnswer{ID: s.Permission.ID, Allow: *b.Allow}})
	s.Permission = nil
	d.answered(s, now)
	d.mu.Unlock()
	d.start(o, r)
	WriteJSON(w, http.StatusOK, o)
}

// answer answers the open question of a session with a sessionSend order.
func (d *DirectOrders) answer(w http.ResponseWriter, r *http.Request) {
	if !d.ordersFrom(w, r) {
		return
	}
	var a session.QuestionAnswer
	err := ReadJSON(r, maxOrderBody, &a)
	if err != nil || a.ID == "" || a.Items == nil {
		WriteError(w, http.StatusBadRequest, "body must be a RunnerAnswer {id, items, note?}")
		return
	}
	now := d.clock()
	d.mu.Lock()
	s, ok := d.sessions[r.PathValue("id")]
	switch {
	case !ok:
		d.mu.Unlock()
		WriteError(w, http.StatusNotFound, "not found")
		return
	case s.Question == nil || s.Question.ID != a.ID:
		d.mu.Unlock()
		WriteError(w, http.StatusConflict, "no such question is open")
		return
	}
	o := d.sendOrder(s, now, now.Add(answerWait), session.SendPayload{Session: s.Session, Answer: &a})
	s.Question = nil
	d.answered(s, now)
	d.mu.Unlock()
	d.start(o, r)
	WriteJSON(w, http.StatusOK, o)
}

// answered sets the session to working until the next report. The caller holds mu.
func (d *DirectOrders) answered(s session.RunnerSession, now time.Time) {
	s.State, s.UpdatedAt = session.SessionWorking, now
	d.sessions[s.ID] = s
}

func (d *DirectOrders) sendOrder(s session.RunnerSession, now, expires time.Time, p session.SendPayload) orders.WorkOrder {
	return orders.WorkOrder{ID: "wo-" + app.RandomHex(4), Runner: s.Runner, Runtime: s.Session.Workspace.Account.Provider,
		Suggestion: s.Order, CreatedAt: now, ExpiresAt: expires, State: orders.StateQueued, Payload: p}
}

// ordersFrom refuses a daemon credential: daemons do not order each other, except to read (orders.ReadOnly). The daemon of
// home gives orders: it starts the sessions.
func (d *DirectOrders) ordersFrom(w http.ResponseWriter, r *http.Request) bool {
	if c, _ := CallerFrom(r.Context()); c.IsDaemon() && !d.fromHome(c) {
		WriteError(w, http.StatusForbidden, "only an app gives orders")
		return false
	}
	return true
}

func (d *DirectOrders) fromHome(c Caller) bool { return c.IsDaemon() && c.Machine == d.home() }

// start runs o in the background unless it runs already. The order outlives the request r and keeps its trace.
// The caller goes with the order: an order from loopback, from an app of the group or from home skips the allow list.
func (d *DirectOrders) start(o orders.WorkOrder, r *http.Request) {
	c, _ := CallerFrom(r.Context())
	caller := c.Name
	if c.Loopback {
		caller = "loopback"
	}
	d.mu.Lock()
	if _, ok := d.states[o.ID]; ok {
		d.mu.Unlock()
		return
	}
	d.states[o.ID] = orders.StateQueued
	d.mu.Unlock()
	ctx, line := obs.Unit(obs.WithLogger(context.WithoutCancel(r.Context()), d.Log), "order", string(o.Payload.Op()))
	line.Add(slog.String("order", o.ID), slog.String("runtime", o.Runtime), slog.String("via", "direct"),
		slog.String("caller", caller), slog.String("id", r.Header.Get(RequestID)))
	if l, ok := o.Payload.(session.LaunchRequest); ok && l.Key != "" {
		line.Add(slog.String("key", l.Key))
	}
	// No caller gives the zero Caller, which is not trusted.
	facts := orders.Caller{Trusted: c.Trusted(), Daemon: c.IsDaemon()}
	if d.fromHome(c) {
		// The order of home is an order that the daemon gives itself.
		facts = orders.Caller{Trusted: true}
	}
	d.wg.Go(func() {
		defer func() {
			d.mu.Lock()
			delete(d.states, o.ID)
			d.mu.Unlock()
		}()
		accepted := false
		res, out := d.runner.Run(ctx, o, orders.Hooks{Caller: facts, Accepted: func() {
			accepted = true
			d.mu.Lock()
			d.states[o.ID] = orders.StateAcked
			d.mu.Unlock()
		}})
		var failed error
		switch {
		case out == orders.Busy:
			line.Add(slog.Bool("busy", true))
			line.End(nil)
			return
		case out != orders.Ran: // a result of an earlier run
		case res.State == orders.ResultExpired:
			line.Add(slog.Bool("expired", true))
		case res.State == orders.ResultFailed:
			// An order that failed before the runtime started is refused.
			line.Add(slog.Bool("started", accepted))
			failed = errors.New(res.Result.Error)
		}
		line.End(failed)
		d.runner.MarkSent(o.ID)
	})
}

// ClaimRoutes serves POST /v1/sessions/claim (loopback only): it gives a start key to a live session
// that the daemon did not start, so a keyed start reuses it.
type ClaimRoutes struct {
	Log *slog.Logger

	runner  *orders.Runner
	onClaim func(c session.Claim, role string) // nil: no row
}

func NewClaimRoutes(r *orders.Runner, onClaim func(c session.Claim, role string)) *ClaimRoutes {
	return &ClaimRoutes{Log: slog.Default(), runner: r, onClaim: onClaim}
}

// Routes gives the route of the claim.
func (c *ClaimRoutes) Routes() []Route {
	return []Route{{Pattern: "POST /v1/sessions/claim", Access: LoopbackOnly, Handle: c.post}}
}

func (c *ClaimRoutes) post(w http.ResponseWriter, r *http.Request) {
	var req orders.ClaimRequest
	if !Decode(w, r, maxClaimBody, "claim: ", &req) {
		return
	}
	claim, err := c.runner.Claim(r.Context(), req)
	if err != nil {
		Fail(w, err)
		return
	}
	if claim.Changed {
		//nolint:sloglint // the line has no trace id, as before the move
		c.Log.Info("session claimed", "session", claim.Session.ID, "key", claim.Session.Key, "previous", claim.Previous, "freed", claim.Freed)
		if c.onClaim != nil {
			c.onClaim(claim, req.Role)
		}
	}
	WriteJSON(w, http.StatusOK, claim)
}
