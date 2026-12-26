package approve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxBody         = 64 << 10
	maxRecent       = 50
	defaultRecent   = 20
	maxActivityRows = 100000
)

// ActivityRows reads the rows of the events table (events.Store).
type ActivityRows interface {
	Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]wire.Event, error)
}

// EventAdder writes event rows (capture.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d wire.EventDraft)
}

// Wrapper runs a handler on home (ci.Forward).
type Wrapper interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

var activityKinds = []string{wire.KindApprovalAllowed, wire.KindApprovalHeld, wire.KindKeepGoingAnswered, wire.KindKeepGoingSkipped}

// Routes are the /v1/approvals routes. They run on home; a member forwards them.
type Routes struct {
	store  *Store
	rows   ActivityRows
	events EventAdder
	fwd    Wrapper
	self   func() string
	clock  func() time.Time
}

// NewRoutes makes the routes. rows and events can be nil. self gives the machine name.
func NewRoutes(store *Store, rows ActivityRows, events EventAdder, fwd Wrapper, self func() string, clock func() time.Time) *Routes {
	if clock == nil {
		clock = time.Now
	}
	return &Routes{store: store, rows: rows, events: events, fwd: fwd, self: self, clock: clock}
}

func (r *Routes) Routes() []server.Route {
	home := func(h http.HandlerFunc) http.HandlerFunc {
		if r.fwd == nil {
			return h
		}
		return r.fwd.Wrap(h)
	}
	return []server.Route{
		{Pattern: "GET /v1/approvals/settings", Access: server.Member, Handle: home(r.get)},
		{Pattern: "PUT /v1/approvals/settings", Access: server.Member, Handle: home(r.put)},
		{Pattern: "GET /v1/approvals/activity", Access: server.Member, Handle: home(r.activity)},
	}
}

func (r *Routes) get(w http.ResponseWriter, _ *http.Request) {
	server.WriteJSON(w, http.StatusOK, r.store.Get())
}

// from gives the machine of the caller.
func (r *Routes) from(req *http.Request) string {
	c, _ := server.CallerFrom(req.Context())
	m := c.Machine
	if m == "" {
		m = c.Name
	}
	if c.Loopback || m == "" {
		m = r.self()
	}
	return m
}

func (r *Routes) put(w http.ResponseWriter, req *http.Request) {
	var next wire.ApprovalSettings
	if !server.Decode(w, req, maxBody, "", &next) {
		return
	}
	by := "app"
	if req.URL.Query().Get("by") == "cli" {
		by = "cli"
	}
	from := r.from(req)
	old := r.store.Get()
	out, err := r.store.Put(next, by+"@"+from)
	var stale *StaleError
	switch {
	case errors.As(err, &stale):
		server.WriteJSON(w, http.StatusConflict, map[string]any{"error": ErrStale.Error(), "current": stale.Current})
		return
	case errors.Is(err, ErrInvalid):
		server.WriteError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": "))
		return
	case err != nil:
		server.Fail(w, err)
		return
	}
	r.changed(req.Context(), old, out, by, from)
	server.WriteJSON(w, http.StatusOK, out)
}

// changed writes the settings.changed row when a top-level key changed.
func (r *Routes) changed(ctx context.Context, old, now wire.ApprovalSettings, by, from string) {
	if r.events == nil {
		return
	}
	var keys []string
	for _, k := range []struct {
		name string
		a, b any
	}{{"autoApprove", old.AutoApprove, now.AutoApprove}, {"rules", old.Rules, now.Rules}, {"alwaysAsk", old.AlwaysAsk, now.AlwaysAsk}, {"keepGoing", old.KeepGoing, now.KeepGoing}} {
		if k.a != k.b {
			keys = append(keys, k.name)
		}
	}
	if len(keys) == 0 {
		return
	}
	payload, _ := json.Marshal(map[string]any{"section": "approvals", "keys": keys, "from": from})
	r.events.AddSession(ctx, "", wire.EventDraft{
		ID: fmt.Sprintf("approvals:%s:settings:%d", r.self(), now.Revision), At: r.clock(), Kind: wire.KindSettingsChanged,
		ActorType: wire.ActorHuman, Via: by, Summary: "Approval settings changed from " + from, Payload: payload,
	})
}

func (r *Routes) activity(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	now := r.clock()
	since := now.Add(-24 * time.Hour)
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			server.WriteError(w, http.StatusBadRequest, "Give since as an RFC 3339 time.")
			return
		}
		since = t
	}
	limit := defaultRecent
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			server.WriteError(w, http.StatusBadRequest, "Give limit as a number of 1 or more.")
			return
		}
		limit = n
	}
	a, err := r.Activity(req.Context(), since, limit)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, a)
}

// Activity counts the automatic decisions since a time and lists the latest rows, newest first.
func (r *Routes) Activity(ctx context.Context, since time.Time, limit int) (wire.ApprovalActivity, error) {
	out := wire.ApprovalActivity{Since: since.UTC(), Counts: map[wire.ApprovalRule]int{}, Recent: []wire.Event{}}
	for _, rule := range wire.ApprovalRuleList {
		out.Counts[rule] = 0
	}
	if r.rows == nil {
		return out, nil
	}
	rows, err := r.rows.Between(ctx, activityKinds, since, r.clock().Add(time.Minute), maxActivityRows)
	if err != nil {
		return out, err
	}
	for _, e := range rows {
		switch e.Kind {
		case wire.KindApprovalAllowed:
			var p struct {
				Rule wire.ApprovalRule `json:"rule"`
			}
			if json.Unmarshal(e.Payload, &p) == nil {
				if _, known := out.Counts[p.Rule]; known {
					out.Counts[p.Rule]++
				}
			}
		case wire.KindKeepGoingAnswered:
			out.Answered++
		}
	}
	limit = min(max(limit, 1), maxRecent)
	recent := slices.Clone(rows[max(0, len(rows)-limit):])
	slices.Reverse(recent)
	out.Recent = recent
	return out, nil
}
