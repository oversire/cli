package usage

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/runtime/oversire"
	"github.com/oversire/cli/wire"
)

// visorQueue is the most turns that wait for the next flush.
const visorQueue = 1024

// VisorUsageReader gives the token totals of an oversire session (*oversire.Runtime).
type VisorUsageReader interface {
	SessionUsage(ctx context.Context, id string) (agentvisor.SessionUsage, bool)
}

// VisorUsage queues a finished turn of an oversire session. It never blocks.
func (c *Capture) VisorUsage(t oversire.VisorTurn) {
	c.qmu.Lock()
	full := len(c.visorQ) >= visorQueue
	if !full {
		c.visorQ = append(c.visorQ, t)
	}
	c.qmu.Unlock()
	if full {
		c.o.Log.Warn("usage: the visor queue is full; a turn is dropped", "session", t.Session)
		return
	}
	select {
	case c.visorWake <- struct{}{}:
	default:
	}
}

// flushVisor writes the queued turns now. A flush that runs at the same time waits for the first.
func (c *Capture) flushVisor(ctx context.Context) {
	c.vmu.Lock()
	defer c.vmu.Unlock()
	c.qmu.Lock()
	q := c.visorQ
	c.visorQ = nil
	c.qmu.Unlock()
	if len(q) == 0 {
		return
	}
	idx := c.index()
	var rows []wire.TokenUsage
	for _, t := range q {
		rows = append(rows, c.visorRows(t, idx)...)
	}
	if err := c.appendRows(ctx, rows); err != nil {
		c.o.Log.Warn("usage: write the visor rows", "err", err)
	}
}

func (c *Capture) visorRows(t oversire.VisorTurn, idx ledgerIndex) []wire.TokenUsage {
	if t.HarnessSession == "" {
		return nil
	}
	var s wire.DaemonSession
	var inBook bool
	if c.o.Sessions != nil {
		s, inBook = c.o.Sessions.Get(t.Session)
	}
	harness := cmp.Or(t.Harness, s.Harness)
	var counts []agentwire.Usage
	if harness == digest.Claude {
		if _, err := c.reader.Find(t.HarnessSession); !errors.Is(err, digest.ErrNoSession) {
			return nil
		}
		counts = t.Messages
	} else if counts = t.Models; len(counts) == 0 {
		counts = []agentwire.Usage{t.Usage}
	}
	recs := idx[t.HarnessSession]
	item, rec := c.item(ClaudeMessage{At: t.At, Cwd: s.Cwd, Branch: s.Branch}, s, inBook, "", recs)
	role := keyRole(s.Key)
	if rec != nil {
		role = rec.Role
	}
	var out []wire.TokenUsage
	for _, u := range counts {
		tokens := countsOf(u.Input, u.Output, u.CacheRead, u.CacheCreation, u.CacheCreation5m, u.CacheCreation1h, u.Reasoning)
		if tokens.IsZero() {
			continue
		}
		model := cmp.Or(u.Model, t.Model, s.Model, "unknown")
		row := wire.TokenUsage{At: t.At, Machine: c.o.Machine, Harness: harness, Model: model, Session: t.HarnessSession, Tokens: tokens,
			Runtime: wire.RuntimeOversire, Agent: s.Profile, ObservedAccount: s.Account, Subagent: u.ParentToolUseID, Role: role, Item: item,
			Repo: repoOf(s.Cwd)}
		if harness == digest.Claude {
			if u.MessageID == "" {
				continue
			}
			row.ID = "claude:" + u.MessageID
		} else {
			row.ID = fmt.Sprintf("%s:%s:%d:%s", harness, t.HarnessSession, t.Seq, model)
		}
		row.Phase = Classify(PhaseInput{Subagent: u.ParentToolUseID != "", Role: role})
		out = append(out, row)
	}
	return out
}

// countsOf splits the cache writes by lifetime. A write with no known lifetime counts as 5 minutes,
// as the transcript reader does with no cache_creation object.
func countsOf(input, output, cacheRead, creation, c5m, c1h, reasoning int64) wire.TokenCounts {
	return wire.TokenCounts{Input: input, Output: output, CacheRead: cacheRead, CacheWrite5m: c5m + max(0, creation-c5m-c1h),
		CacheWrite1h: c1h, Reasoning: reasoning}
}

func visorTotal(u agentvisor.Usage) wire.TokenCounts {
	return countsOf(u.Input, u.Output, u.CacheRead, u.CacheCreation, u.CacheCreation5m, u.CacheCreation1h, u.Reasoning)
}
