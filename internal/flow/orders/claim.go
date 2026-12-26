package orders

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// ClaimRows writes the session.claimed row when a session gets a start key.
type ClaimRows struct{ w session.RowWriter }

func NewClaimRows(w session.RowWriter) *ClaimRows { return &ClaimRows{w: w} }

// OnClaim writes one row for a claim that changed the key.
func (r *ClaimRows) OnClaim(c session.Claim, role string) {
	s, now := c.Session, time.Now()
	summary := "Session holds " + s.Key
	if role != "" {
		summary += " (" + role + ")"
	}
	pl := map[string]any{"key": s.Key, "runtime": s.Runtime}
	if role != "" {
		pl["role"] = role
	}
	if c.Previous != "" {
		pl["previous"] = c.Previous
	}
	if len(c.Freed) > 0 {
		pl["freed"] = c.Freed
	}
	payload, _ := json.Marshal(pl) // strings and lists of strings always encode
	r.w.AddFor(context.Background(), s, event.Draft{
		ID:   session.ID("claim", s.ID, s.Key, strconv.FormatInt(now.UnixMilli(), 10)),
		Kind: session.KindSessionClaimed, ActorType: event.ActorAgent, Via: "cli", At: now,
		Summary: summary, Payload: payload,
	})
}
