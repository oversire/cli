package transcript

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	agentvisor "github.com/trebi-ai/agent-visor"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/digest"
	"github.com/oversire/cli/internal/session/spankind"
	"github.com/oversire/cli/internal/usage"
)

// visorQueue is the most turns that wait for the next flush.
const visorQueue = 1024

// VisorUsageReader gives the token totals and the spans of an oversire session (*visor.Runtime).
type VisorUsageReader interface {
	SessionUsage(ctx context.Context, id string) (agentvisor.SessionUsage, bool)
	SessionSpans(ctx context.Context, id string, after uint64) (agentvisor.SessionSpans, bool)
}

// VisorUsage queues a finished turn of an oversire session. It never blocks.
func (c *Capture) VisorUsage(t session.VisorTurn) {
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
	var rows []usage.TokenUsage
	for _, t := range q {
		rows = append(rows, c.visorRows(t, idx)...)
	}
	if err := c.appendRows(ctx, rows); err != nil {
		c.o.Log.WarnContext(ctx, "usage: write the visor rows", "err", err)
	}
	read := map[string]bool{}
	for _, t := range q {
		if !read[t.Session] {
			read[t.Session] = true
			c.visorSpans(ctx, t, idx)
		}
	}
}

// hasClaudeTranscript tells if the Claude transcript of the harness session exists.
func (c *Capture) hasClaudeTranscript(id string) bool {
	home, _ := c.transcriptHome(agentwire.Claude)
	_, err := agentwire.FindTranscript(agentwire.Claude, home, id)
	return !errors.Is(err, agentwire.ErrNoTranscript)
}

// visorSession gives the book session of a turn and its harness.
func (c *Capture) visorSession(t session.VisorTurn) (s session.DaemonSession, inBook bool, harness string) {
	if c.o.Sessions != nil {
		s, inBook = c.o.Sessions.Get(t.Session)
	}
	return s, inBook, cmp.Or(t.Harness, s.Harness)
}

// visorSpans writes the spans of an oversire session that closed after the stored seq, then stores the new seq.
// A Claude session with a transcript gets its spans from the transcript. A visor error keeps the seq.
func (c *Capture) visorSpans(ctx context.Context, t session.VisorTurn, idx ledgerIndex) {
	if c.o.Visor == nil || t.HarnessSession == "" {
		return
	}
	s, inBook, harness := c.visorSession(t)
	if harness == digest.Claude && c.hasClaudeTranscript(t.HarnessSession) {
		return
	}
	c.mu.Lock()
	err := c.load(ctx)
	after, tools := c.state.VisorSeq[t.Session], c.tools
	c.mu.Unlock()
	if err != nil {
		c.o.Log.WarnContext(ctx, "usage: write the visor spans", "err", err)
		return
	}
	got, ok := c.o.Visor.SessionSpans(ctx, t.Session, after)
	if !ok {
		return
	}
	recs := idx[t.HarnessSession]
	role := keyRole(s.Key)
	rows := make([]usage.AgentSpan, 0, len(got.Spans))
	for _, sp := range got.Spans {
		if sp.End.IsZero() {
			continue
		}
		item, tie, rec := c.itemTie(tieInput{At: sp.Start, Cwd: s.Cwd, Branch: s.Branch, Session: s, InBook: inBook, Recs: recs})
		r := usage.AgentSpan{ID: "visor:" + sp.ID, Start: sp.Start, End: sp.End, Machine: c.o.Machine, Harness: harness,
			Session: t.HarnessSession, Source: usage.SpanDaemon, Turn: sp.Turn, Runtime: agent.RuntimeOversire, Agent: s.Profile,
			Item: item, Tie: tie, Repo: repoOf(s.Cwd)}
		if !visorKind(&r, sp, tools, s.Cwd, cmp.Or(t.Model, s.Model)) {
			continue
		}
		rl := role
		if rec != nil {
			rl = rec.Role
		}
		r.Phase = Classify(PhaseInput{Role: rl})
		if _, err := usage.NormalizeSpan(r); err != nil {
			c.o.Log.WarnContext(ctx, "usage: skip a visor span", "err", err)
			continue
		}
		rows = append(rows, r)
	}
	if err := c.appendSpans(ctx, rows); err != nil {
		c.o.Log.WarnContext(ctx, "usage: write the visor spans", "err", err)
		return
	}
	c.storeVisorSeq(ctx, t.Session, got.Seq)
}

// visorKind gives r the kind, the name and the model of the visor span. A span type with no kind gives false.
func visorKind(r *usage.AgentSpan, sp agentvisor.Span, tools spankind.Tools, cwd, model string) bool {
	switch sp.Type {
	case agentvisor.SpanModel:
		r.Kind, r.Sub, r.Model = usage.SpanModel, "response", model
	case agentvisor.SpanTool:
		r.Kind, r.Sub, r.Name = tools.Tool(r.Harness, cwd, sp.Tool, nil)
	case agentvisor.SpanRequest:
		// The visor ends a request at its answer, so the end is exact.
		r.Kind, r.Sub, r.Name = usage.SpanYou, "approval", sp.Tool
		if k, sub, _ := tools.Tool(r.Harness, cwd, sp.Tool, nil); k == usage.SpanYou {
			r.Sub = sub
		}
	default:
		return false
	}
	return true
}

func (c *Capture) storeVisorSeq(ctx context.Context, sessionID string, seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.state.VisorSeq[sessionID]; !ok || old != seq {
		c.state.VisorSeq[sessionID] = seq
		if err := c.o.DB.Docs(visorSeqKind).Put(context.WithoutCancel(ctx), sessionID, seq); err != nil {
			c.o.Log.WarnContext(ctx, "usage: save the state", "err", err)
		}
	}
	c.saveHeld(ctx)
}

func (c *Capture) visorRows(t session.VisorTurn, idx ledgerIndex) []usage.TokenUsage {
	if t.HarnessSession == "" {
		return nil
	}
	s, inBook, harness := c.visorSession(t)
	var counts []agentwire.Usage
	if harness == digest.Claude {
		if c.hasClaudeTranscript(t.HarnessSession) {
			return nil
		}
		counts = t.Messages
	} else if counts = t.Models; len(counts) == 0 {
		counts = []agentwire.Usage{t.Usage}
	}
	recs := idx[t.HarnessSession]
	item, tie, rec := c.itemTie(tieInput{At: t.At, Cwd: s.Cwd, Branch: s.Branch, Session: s, InBook: inBook, Recs: recs})
	role := keyRole(s.Key)
	if rec != nil {
		role = rec.Role
	}
	var out []usage.TokenUsage
	for _, u := range counts {
		tokens := countsOf(u.Input, u.Output, u.CacheRead, u.CacheCreation, u.CacheCreation5m, u.CacheCreation1h, u.Reasoning)
		if tokens.IsZero() {
			continue
		}
		model := cmp.Or(u.Model, t.Model, s.Model, "unknown")
		row := usage.TokenUsage{At: t.At, Machine: c.o.Machine, Harness: harness, Model: model, Session: t.HarnessSession, Tokens: tokens,
			Runtime: agent.RuntimeOversire, Agent: s.Profile, ObservedAccount: s.Account, Subagent: u.ParentToolUseID, Role: role, Item: item,
			Tie: tie, Repo: repoOf(s.Cwd)}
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
func countsOf(input, output, cacheRead, creation, c5m, c1h, reasoning int64) usage.TokenCounts {
	return usage.TokenCounts{Input: input, Output: output, CacheRead: cacheRead, CacheWrite5m: c5m + max(0, creation-c5m-c1h),
		CacheWrite1h: c1h, Reasoning: reasoning}
}

func visorTotal(u agentvisor.Usage) usage.TokenCounts {
	return countsOf(u.Input, u.Output, u.CacheRead, u.CacheCreation, u.CacheCreation5m, u.CacheCreation1h, u.Reasoning)
}
