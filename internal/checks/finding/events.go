package finding

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// Events takes the rows of the events table (capture.Writer).
type Events interface {
	AddSession(ctx context.Context, session string, d event.Draft)
}

// eventRepo is the repo of a row. The findings of a machine have no repo.
func eventRepo(repo string) string {
	if strings.Contains(repo, "/") {
		return repo
	}
	return ""
}

func raw(m map[string]any) json.RawMessage {
	b, _ := json.Marshal(m)
	return b
}

// openedDraft is the row for a finding that the detector found for the first time. The evidence stays out of the row.
func openedDraft(f checks.VerifyFinding) event.Draft {
	return event.Draft{
		ID: session.ID("verify", f.ID, "opened"), At: f.OpenedAt, Kind: checks.KindVerifyFindingOpened, Item: f.Item, Repo: eventRepo(f.Repo),
		ActorType: event.ActorSystem, Actor: "oversire", Via: "verify", Summary: f.Title + " in " + f.Repo,
		Payload: raw(map[string]any{"finding": f.ID, "repo": f.Repo, "detector": f.Detector, "severity": f.Severity, "minutes30d": f.Minutes30d}),
	}
}

// changedDraft is the row for a change of the state. by is "human", "agent" or "detector".
func changedDraft(f checks.VerifyFinding, from checks.VerifyFindingState, by, reason string) event.Draft {
	at := f.OpenedAt
	if f.ChangedAt != nil {
		at = *f.ChangedAt
	}
	d := event.Draft{
		ID: session.ID("verify", f.ID, string(f.State), strconv.FormatInt(at.Unix(), 10)), At: at, Kind: checks.KindVerifyFindingChanged, Item: f.Item,
		Repo: eventRepo(f.Repo), ActorType: event.ActorSystem, Actor: "oversire", Via: "verify", Summary: f.Title + ": " + string(f.State),
	}
	switch by {
	case string(checks.ByHuman):
		d.ActorType, d.Actor = event.ActorHuman, ""
	case string(checks.ByAgent):
		d.ActorType, d.Actor = event.ActorAgent, ""
	}
	p := map[string]any{"finding": f.ID, "repo": f.Repo, "from": from, "to": f.State}
	if reason != "" {
		p["reason"] = reason
	}
	if f.Until != nil {
		p["until"] = f.Until.UTC().Format(time.RFC3339)
	}
	if f.Item != "" {
		p["item"] = f.Item
	}
	d.Payload = raw(p)
	return d
}
