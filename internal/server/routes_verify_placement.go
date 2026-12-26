package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/verify"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
)

const maxPlacementBody = 16 << 10

// PlacementEvents writes the event row of a change (capture.Writer).
type PlacementEvents interface {
	AddFor(ctx context.Context, s session.DaemonSession, d event.Draft)
}

// VerifyPlacementRoutes are the routes of the Verify placement. Home keeps it. A member daemon forwards the call to home.
type VerifyPlacementRoutes struct {
	l       *verify.Ledger
	fwd     *Forward
	g       verify.Members
	events  PlacementEvents
	changed func()
	clock   func() time.Time
	mu      sync.Mutex
}

// NewVerifyPlacementRoutes makes the routes. events and changed can be nil.
func NewVerifyPlacementRoutes(l *verify.Ledger, fwd *Forward, g verify.Members, events PlacementEvents, changed func(), clock func() time.Time) *VerifyPlacementRoutes {
	if clock == nil {
		clock = time.Now
	}
	return &VerifyPlacementRoutes{l: l, fwd: fwd, g: g, events: events, changed: changed, clock: clock}
}

func (pr *VerifyPlacementRoutes) Routes() []Route {
	return []Route{
		{Pattern: "GET /v1/verify/placement", Access: Member, Handle: pr.fwd.Wrap(pr.get)},
		{Pattern: "PUT /v1/verify/placement", Access: Member, Handle: pr.fwd.Wrap(pr.put)},
	}
}

func (pr *VerifyPlacementRoutes) get(w http.ResponseWriter, r *http.Request) {
	p, err := pr.l.Placement(r.Context())
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, p)
}

// via names the machine of the caller. A loopback caller is this machine, as in testmap.
func (pr *VerifyPlacementRoutes) via(r *http.Request) string {
	c := caller(r)
	m := c.Machine
	if m == "" {
		m = c.Name
	}
	if c.Loopback || m == "" {
		m = pr.g.Self().Machine
	}
	return m
}

func (pr *VerifyPlacementRoutes) put(w http.ResponseWriter, r *http.Request) {
	var in checks.VerifyPlacement
	if !Decode(w, r, maxPlacementBody, "", &in) {
		return
	}
	self := pr.g.Self().Machine
	known := pr.g.Members()
	for _, name := range in.Order {
		if name != self && !slices.ContainsFunc(known, func(m fleet.GroupMember) bool { return m.Machine == name }) {
			WriteError(w, http.StatusBadRequest, name+" is not a machine of the group.")
			return
		}
	}
	by := pr.via(r)
	pr.mu.Lock()
	defer pr.mu.Unlock()
	old, err := pr.l.Placement(r.Context())
	if err != nil {
		Fail(w, err)
		return
	}
	now := pr.clock()
	out, err := pr.l.SetPlacement(r.Context(), in, by, now)
	if err != nil {
		Fail(w, err)
		return
	}
	var keys []string
	if !slices.Equal(old.Order, out.Order) {
		keys = append(keys, "order")
	}
	if old.Place != out.Place {
		keys = append(keys, "place")
	}
	if len(keys) > 0 {
		via := caller(r).Via()
		if via == "" {
			via = "app@" + by
		}
		pr.record(r.Context(), by, via, keys, now)
		if pr.changed != nil {
			pr.changed()
		}
	}
	WriteJSON(w, http.StatusOK, out)
}

// record writes the settings.changed row of a change. via is app@<by> or cli@<by>.
func (pr *VerifyPlacementRoutes) record(ctx context.Context, by, via string, keys []string, now time.Time) {
	if pr.events == nil {
		return
	}
	what := "Verify order"
	switch {
	case len(keys) == 2:
		what = "Verify order and Send runs to other machines"
	case keys[0] == "place":
		what = "Send runs to other machines"
	}
	payload, _ := json.Marshal(map[string]any{"section": "verify", "keys": keys, "from": by})
	pr.events.AddFor(ctx, session.DaemonSession{}, event.Draft{
		ID: fmt.Sprintf("verifyplacement:%d", now.UnixMilli()), At: now, Kind: "settings.changed",
		ActorType: event.ActorHuman, Via: via, Summary: what + " changed from " + by, Payload: payload,
	})
}
