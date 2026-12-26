package transcript

import (
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

// tieInput holds the clues for the item of a usage row or a span.
type tieInput struct {
	At          time.Time
	Cwd, Branch string
	Task        string
	Session     session.DaemonSession
	InBook      bool
	Recs        []session.TicketSession
	PromptKeys  []string
	EditKeys    []string
	Parent      string
}

// itemTie finds the item of a row and tells how: the task key, the prompt key, the ledger, the book session,
// the worktree, then the item of the main session. One key means exactly one distinct key.
// It also gives the ledger record at the time, for the role.
func (c *Capture) itemTie(in tieInput) (string, usage.SpanTie, *session.TicketSession) {
	rec := ledgerRecord(in.Recs, in.At)
	if keys := uniqueKeys(in.Task); len(keys) == 1 {
		return keys[0], usage.TieTask, rec
	}
	if keys := distinct(in.PromptKeys); len(keys) == 1 {
		return keys[0], usage.TiePrompt, rec
	}
	if rec != nil {
		var batch []string
		for _, r := range in.Recs {
			if !r.At.After(in.At) && rec.At.Sub(r.At) <= batchWindow && !contains(batch, r.Key) {
				batch = append(batch, r.Key)
			}
		}
		if len(batch) == 1 {
			return rec.Key, usage.TieLedger, rec
		}
	}
	if item, tie := c.placeTie(in); item != "" {
		return item, tie, rec
	}
	if keys := distinct(in.EditKeys); len(keys) == 1 {
		return keys[0], usage.TieWorktree, rec
	}
	if in.Parent != "" {
		return in.Parent, usage.TieParent, rec
	}
	return "", "", rec
}

// placeTie gives the item of the book session or of the worktree of the row.
func (c *Capture) placeTie(in tieInput) (string, usage.SpanTie) {
	if c.o.Places == nil {
		return "", ""
	}
	if in.InBook {
		if k := c.o.Places.Item(event.Hint{SessionKey: in.Session.Key}); k != "" {
			return k, usage.TieSession
		}
		if k := c.o.Places.Item(event.Hint{Path: in.Session.Cwd, Branch: in.Session.Branch}); k != "" {
			return k, usage.TieWorktree
		}
	}
	if k := c.o.Places.Item(event.Hint{Path: in.Cwd, Branch: in.Branch}); k != "" {
		return k, usage.TieWorktree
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
