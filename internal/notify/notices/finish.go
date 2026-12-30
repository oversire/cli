package notices

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
)

// finishes gives the notices of the settled turn.ended rows. A row in list of the item says more than its finish.
// The caller does not hold mu.
func (d *Desk) finishes(ctx context.Context, rows []event.Row, sessions []session.DaemonSession, list work.NeedsList) (out []*notice) {
	set := d.s.Settings()
	rows = slices.DeleteFunc(rows, func(e event.Row) bool {
		return muted(set, e.Item, e.Machine) || !set.Notices.SessionDone || !set.ItemNotices(project(e.Item)).AgentDone ||
			slices.ContainsFunc(list.Rows, func(r work.NeedsRow) bool {
				return e.Item != "" && strings.EqualFold(r.Key, e.Item) && r.Kind != work.NeedsDone
			})
	})
	if len(rows) == 0 {
		return nil
	}
	now := d.now()
	after, err := d.s.Log.Between(ctx, []string{session.KindTurnStarted, session.KindTurnEnded, session.KindSubagentEnded, session.KindSessionEnded},
		now.Add(-fresh-settle), now, -1)
	if err != nil {
		slog.WarnContext(ctx, "notices: the rows after a finish", "err", err)
		return nil
	}
	for _, e := range rows {
		s, ok := finisher(sessions, e)
		if !ok || worksOrEnds(after, s, e) {
			continue
		}
		if n := d.finish(ctx, e, s); n != nil {
			out = append(out, n)
		}
	}
	return out
}

// worksOrEnds tells that after has another row of the session in the settle time of e.
func worksOrEnds(after []event.Record, s session.DaemonSession, e event.Row) bool {
	return slices.ContainsFunc(after, func(r event.Record) bool {
		return r.ID != e.ID && r.Machine == e.Machine && names(s, r.Session) && !r.At.Before(e.At) && r.At.Before(e.At.Add(settle))
	})
}

// names tells that the session of an event row is s: the row has the id or the start key.
func names(s session.DaemonSession, id string) bool {
	return id == s.ID || id == s.Key && id != ""
}

// finisher finds the newest session of a turn.ended row. A session that a program reads gives none.
func finisher(sessions []session.DaemonSession, e event.Row) (s session.DaemonSession, ok bool) {
	for _, x := range sessions {
		if x.Machine == e.Machine && names(x, e.Session) && (!ok || x.StateSince.After(s.StateSince)) {
			s, ok = x, true
		}
	}
	return s, ok && s.Overseer == "" && !slices.ContainsFunc([]string{"enhance:", "groom:", "runbook:"}, func(p string) bool {
		return strings.HasPrefix(s.Key, p)
	})
}

// finish gives the notice of a turn that ended with an error, or of a long one that ended with an answer. Else nil.
func (d *Desk) finish(ctx context.Context, e event.Row, s session.DaemonSession) *notice {
	var p struct {
		DurationSec int
		Interrupted bool
	}
	_ = json.Unmarshal(e.Payload, &p) // a row with another payload has no fields
	sounds := d.s.Settings().Notices.Sound
	n := &notice{Notice: Notice{At: e.At, Thread: thread(e.Item), Level: NoticeActive}}
	switch {
	case p.Interrupted:
		return nil
	case (s.State == session.PhaseDone || s.State == session.PhaseFailed) && s.Reason == session.ReasonError:
		n.Title, n.Body, n.Sound = "✕ Agent stopped", excerpt(s.LastMessage, 200), fails.on(sounds)
	case s.State == session.PhaseDone && (s.Reason == session.ReasonTurnEnd || s.Reason == "") && time.Duration(p.DurationSec)*time.Second >= longTurn:
		n.Title, n.Body, n.Sound = "✓ Finished", firstSentence(s.LastMessage, 200), ready.on(sounds)
	default:
		return nil
	}
	it, _ := d.s.Item(e.Item)
	n.ID, n.Route = ID("done:"+cmp.Or(e.Item, s.ID)), "session/"+s.ID
	if e.Item != "" {
		n.Route = "item/" + e.Item + "/session"
	}
	n.Title += " · " + cmp.Or(e.Item, s.Folder(), "Session")
	if n.Subtitle = it.Title; n.Subtitle == "" {
		n.Subtitle = d.s.SessionName(ctx, s)
	}
	// The daemon cannot type into a session with no runtime.
	if s.Runtime != agent.RuntimeCLI {
		n.buttons = append(n.buttons, reply(action("session.send", map[string]any{"session": s.ID, "machine": s.Machine}), "text", "Write to the session"))
	}
	n.buttons = append(n.buttons, route("Open session", n.Route))
	if it.Changes {
		n.buttons = append(n.buttons, route("Review changes", "item/"+e.Item+"/changes"))
	}
	return n
}
