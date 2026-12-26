package approve

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

const (
	maxRecent       = 50
	maxActivityRows = 100000
)

// ActivityRows reads the rows of the events table (events.Store).
type ActivityRows interface {
	Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]event.Record, error)
}

// EventAdder writes event rows (capture.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d event.Draft)
}

// Desk holds the approval settings and their activity on home.
type Desk struct {
	*Store
	rows   ActivityRows
	events EventAdder
	self   func() string
	clock  func() time.Time
}

// NewDesk makes the desk. rows and events can be nil. self gives the machine name.
func NewDesk(store *Store, rows ActivityRows, events EventAdder, self func() string, clock func() time.Time) *Desk {
	if clock == nil {
		clock = time.Now
	}
	return &Desk{Store: store, rows: rows, events: events, self: self, clock: clock}
}

// Change is Put for a person: by is "app" or "cli", and from is the machine of the caller. A change of a top-level
// key writes the settings.changed row.
func (d *Desk) Change(ctx context.Context, next session.ApprovalSettings, by, from string) (session.ApprovalSettings, error) {
	old := d.Get()
	out, err := d.Put(next, by+"@"+from)
	if err != nil {
		return session.ApprovalSettings{}, err
	}
	d.changed(ctx, old, out, by, from)
	return out, nil
}

// changed writes the settings.changed row when a top-level key changed.
func (d *Desk) changed(ctx context.Context, old, now session.ApprovalSettings, by, from string) {
	if d.events == nil {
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
	d.events.AddSession(ctx, "", event.Draft{
		ID: fmt.Sprintf("approvals:%s:settings:%d", d.self(), now.Revision), At: d.clock(), Kind: settings.KindSettingsChanged,
		ActorType: event.ActorHuman, Via: by, Summary: "Approval settings changed from " + from, Payload: payload,
	})
}

// Activity counts the automatic decisions since a time and lists the latest rows, newest first.
func (d *Desk) Activity(ctx context.Context, since time.Time, limit int) (session.ApprovalActivity, error) {
	out := session.ApprovalActivity{Since: since.UTC(), Counts: map[session.ApprovalRule]int{}, Recent: []event.Record{}}
	for _, rule := range session.ApprovalRuleList {
		out.Counts[rule] = 0
	}
	if d.rows == nil {
		return out, nil
	}
	kinds := []string{session.KindApprovalAllowed, session.KindApprovalHeld, session.KindKeepGoingAnswered, session.KindKeepGoingSkipped}
	rows, err := d.rows.Between(ctx, kinds, since, d.clock().Add(time.Minute), maxActivityRows)
	if err != nil {
		return out, err
	}
	for _, e := range rows {
		switch e.Kind {
		case session.KindApprovalAllowed:
			var p struct {
				Rule session.ApprovalRule `json:"rule"`
			}
			if json.Unmarshal(e.Payload, &p) == nil {
				if _, known := out.Counts[p.Rule]; known {
					out.Counts[p.Rule]++
				}
			}
		case session.KindKeepGoingAnswered:
			out.Answered++
		}
	}
	limit = min(max(limit, 1), maxRecent)
	recent := slices.Clone(rows[max(0, len(rows)-limit):])
	slices.Reverse(recent)
	out.Recent = recent
	return out, nil
}
