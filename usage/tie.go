package usage

import (
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

// tieInput holds the clues for the item of a usage row or a span.
type tieInput struct {
	At          time.Time
	Cwd, Branch string
	Task        string
	Session     wire.DaemonSession
	InBook      bool
	Recs        []session.TicketSession
	PromptKeys  []string
	EditKeys    []string
	Parent      string
}

// itemTie finds the item of a row and tells how: the task key, the prompt key, the ledger, the book session,
// the worktree, then the item of the main session. One key means exactly one distinct key.
// It also gives the ledger record at the time, for the role.
func (c *Capture) itemTie(in tieInput) (string, wire.SpanTie, *session.TicketSession) {
	rec := ledgerRecord(in.Recs, in.At)
	if keys := uniqueKeys(in.Task); len(keys) == 1 {
		return keys[0], wire.TieTask, rec
	}
	if keys := distinct(in.PromptKeys); len(keys) == 1 {
		return keys[0], wire.TiePrompt, rec
	}
	if rec != nil {
		var batch []string
		for _, r := range in.Recs {
			if !r.At.After(in.At) && rec.At.Sub(r.At) <= batchWindow && !contains(batch, r.Key) {
				batch = append(batch, r.Key)
			}
		}
		if len(batch) == 1 {
			return rec.Key, wire.TieLedger, rec
		}
	}
	if item, tie := c.placeTie(in); item != "" {
		return item, tie, rec
	}
	if keys := distinct(in.EditKeys); len(keys) == 1 {
		return keys[0], wire.TieWorktree, rec
	}
	if in.Parent != "" {
		return in.Parent, wire.TieParent, rec
	}
	return "", "", rec
}

// placeTie gives the item of the book session or of the worktree of the row.
func (c *Capture) placeTie(in tieInput) (string, wire.SpanTie) {
	if c.o.Places == nil {
		return "", ""
	}
	if in.InBook {
		if k := c.o.Places.Item(events.Hint{SessionKey: in.Session.Key}); k != "" {
			return k, wire.TieSession
		}
		if k := c.o.Places.Item(events.Hint{Path: in.Session.Cwd, Branch: in.Session.Branch}); k != "" {
			return k, wire.TieWorktree
		}
	}
	if k := c.o.Places.Item(events.Hint{Path: in.Cwd, Branch: in.Branch}); k != "" {
		return k, wire.TieWorktree
	}
	return "", ""
}

func distinct(l []string) []string {
	var out []string
	for _, s := range l {
		if !contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
