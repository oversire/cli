package verify

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// TurnRows reads the events table (event.Log).
type TurnRows interface {
	Between(ctx context.Context, kinds []string, since, until time.Time, limit int) ([]event.Row, error)
}

// maxBypassRows caps the turn.ended rows of one stats call.
const maxBypassRows = 50000

// maxBypassList caps the agents and the repos of the bypass block.
const maxBypassList = 20

// Bypass sums the turn.ended rows: the counts of the hooks, and the Orca turns that no hook saw.
// With org set, only the rows of a repo in that org count.
func Bypass(rows []event.Row, org string) checks.VerifyBypass {
	q := StatsQuery{Org: org}
	var total checks.VerifyBypassCounts
	agents, repos := map[string]*checks.VerifyBypassCounts{}, map[string]*checks.VerifyBypassCounts{}
	add := func(m map[string]*checks.VerifyBypassCounts, name string, c checks.VerifyBypassCounts) {
		t := m[name]
		if t == nil {
			t = &checks.VerifyBypassCounts{}
			m[name] = t
		}
		t.Add(c)
	}
	for _, e := range rows {
		if e.Kind != session.KindTurnEnded || !q.org(e.Repo) {
			continue
		}
		var p struct {
			Verified int    `json:"testsVerified"`
			Local    int    `json:"testsLocal"`
			Escapes  int    `json:"verifyBypasses"`
			Refused  int    `json:"verifyRedirects"`
			Hooks    int    `json:"hookBypasses"`
			Runtime  string `json:"runtime"`
		}
		_ = json.Unmarshal(e.Payload, &p)
		var c checks.VerifyBypassCounts
		switch {
		case e.Actor.Via == "hook":
			c = checks.VerifyBypassCounts{Turns: 1, Verified: p.Verified, Local: p.Local, Escapes: p.Escapes, Refused: p.Refused, HookBypasses: p.Hooks}
		case e.Actor.Via == "daemon" && p.Runtime == agent.RuntimeOrca:
			c = checks.VerifyBypassCounts{UnseenTurns: 1}
		default:
			continue
		}
		total.Add(c)
		add(agents, e.Actor.Name, c)
		add(repos, e.Repo, c)
	}
	return checks.VerifyBypass{VerifyBypassCounts: total, Agents: bypassList(agents), Repos: bypassList(repos)}
}

// bypassList sorts by local (descending), then not seen turns (descending), then name, and keeps the first rows.
func bypassList(m map[string]*checks.VerifyBypassCounts) []checks.VerifyBypassRow {
	out := make([]checks.VerifyBypassRow, 0, len(m))
	for name, c := range m {
		out = append(out, checks.VerifyBypassRow{Name: name, VerifyBypassCounts: *c})
	}
	slices.SortFunc(out, func(a, b checks.VerifyBypassRow) int {
		return cmp.Or(cmp.Compare(b.Local, a.Local), cmp.Compare(b.UnseenTurns, a.UnseenTurns), strings.Compare(a.Name, b.Name))
	})
	return out[:min(len(out), maxBypassList)]
}
