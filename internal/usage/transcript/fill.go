package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/digest"
	"github.com/oversire/cli/internal/usage"
)

// fillBudget is the longest time that Fill waits for a transcript read.
const fillBudget = 2 * time.Second

// Fill adds time and tokens to a turn.ended, subagent.ended or session.ended draft. The time comes from the
// spans of the session; it needs only the harness session. Claude, Codex, omp and OpenCode sessions give their
// token counts from their transcripts. A session of the oversire runtime also gives them from its visor rows.
// A late or failed read leaves the tokens out.
func (c *Capture) Fill(ctx context.Context, d *event.Draft, s session.DaemonSession) {
	s, ok := c.withHarnessSession(ctx, s)
	if !ok {
		return
	}
	var pl map[string]json.RawMessage
	if len(d.Payload) > 0 && json.Unmarshal(d.Payload, &pl) != nil {
		return
	}
	if pl == nil { // no payload, or null
		pl = map[string]json.RawMessage{}
	}
	w, ok := fillWindowOf(d, pl, s.HarnessSession)
	if !ok {
		return
	}
	reader := c.hasTranscriptHome(s.Harness)
	visor := s.Runtime == agent.RuntimeOversire
	// The queued hook spans go to held first, so that the read of the transcript can adopt them.
	c.flushSpans(ctx)
	synced, fromVisor := c.readForFill(ctx, s, w.final, reader, visor)
	c.writeHeld(ctx)
	changed := false
	if t := c.timeOf(ctx, w.spans, w.since, w.until); !t.IsZero() {
		pl["time"], _ = json.Marshal(t)
		changed = true
	}
	if (reader || visor) && (!reader || synced) && c.fillTokens(ctx, pl, d.Kind, w.rows, s, fromVisor) {
		changed = true
	}
	if !changed {
		return
	}
	if b, err := json.Marshal(pl); err == nil {
		d.Payload = b
	}
}

// withHarnessSession gives s with its vendor session id. An Orca session with no id gets it from its transcript.
func (c *Capture) withHarnessSession(ctx context.Context, s session.DaemonSession) (session.DaemonSession, bool) {
	if s.HarnessSession != "" {
		return s, true
	}
	if s.Runtime != agent.RuntimeOrca || !isLinkHarness(s.Harness) {
		return s, false
	}
	id, ok := c.linkForWithin(ctx, s)
	s.HarnessSession = id
	return s, ok
}

// fillWindow tells which usage rows and spans a draft counts.
type fillWindow struct {
	rows  usage.UsageSumFilter
	spans usage.SpanFilter
	// since and until clip the time of the spans.
	since, until time.Time
	// final names the session whose last events are final, as in Sync.
	final string
}

// fillWindowOf gives the window of the draft. Only the three end kinds have one.
func fillWindowOf(d *event.Draft, pl map[string]json.RawMessage, harnessSession string) (fillWindow, bool) {
	w := fillWindow{rows: usage.UsageSumFilter{Session: harnessSession}, spans: usage.SpanFilter{Session: harnessSession}}
	switch d.Kind {
	case session.KindTurnEnded:
		var dur int
		_ = json.Unmarshal(pl["durationSec"], &dur)
		start := d.At.Add(-time.Duration(dur) * time.Second)
		w.rows.Since, w.rows.Until = start.Add(-time.Second), d.At.Add(time.Second)
		// durationSec is rounded, so the clip starts half a second early. The end is the Stop hook.
		w.spans.Agent, w.spans.Since, w.spans.Until = usage.AgentMain, w.rows.Since, d.At
		w.since, w.until = start.Add(-500*time.Millisecond), d.At
	case session.KindSubagentEnded:
		var id string
		_ = json.Unmarshal(pl["agentId"], &id)
		if id == "" {
			return w, false
		}
		w.rows.Subagent, w.final = id, id
		w.spans.Agent = id
	case session.KindSessionEnded:
		w.rows.Subagent, w.final = "*", "*"
	default:
		return w, false
	}
	return w, true
}

// readForFill reads the transcript of the session. synced tells that the store has the rows of the session,
// fromVisor that the visor of the session gives them.
func (c *Capture) readForFill(ctx context.Context, s session.DaemonSession, final string, reader, visor bool) (synced, fromVisor bool) {
	if !reader {
		return visor, visor
	}
	ok, missing := c.syncTranscriptWithin(ctx, s.Harness, s.HarnessSession, final)
	if s.Harness == digest.Claude {
		fromVisor = visor && missing
		return ok || fromVisor, fromVisor
	}
	return ok || visor, visor
}

// fillTokens sets tokens (and the model of a subagent) in pl. It tells if it set them.
func (c *Capture) fillTokens(ctx context.Context, pl map[string]json.RawMessage, kind string, f usage.UsageSumFilter, s session.DaemonSession, fromVisor bool) bool {
	var sum usage.TokenCounts
	var have bool
	if fromVisor {
		c.flushVisor(ctx)
		if kind == session.KindSessionEnded && c.o.Visor != nil {
			if u, ok := c.o.Visor.SessionUsage(ctx, s.ID); ok {
				sum, have = visorTotal(u.Total), true
			}
		}
	}
	if !have {
		var err error
		if sum, _, err = c.o.Store.UsageSum(ctx, f); err != nil {
			return false
		}
	}
	if sum.IsZero() {
		return false
	}
	pl["tokens"], _ = json.Marshal(sum)
	if kind == session.KindSubagentEnded {
		if m, err := c.o.Store.UsageModel(ctx, f); err == nil && m != "" {
			pl["model"], _ = json.Marshal(m)
		}
	}
	return true
}

// timeOf adds the time of the spans of f: one lane for each agent, each clipped to [since, until).
// A turn does not count the wait for the prompt that started it: that question belongs to the turn before.
func (c *Capture) timeOf(ctx context.Context, f usage.SpanFilter, since, until time.Time) usage.AgentTimeSplit {
	var t usage.AgentTimeSplit
	spans, _, _, err := c.o.Store.Spans(ctx, f)
	if err != nil {
		c.o.Log.DebugContext(ctx, "usage: read the spans for the time", "err", err)
		return t
	}
	lanes := map[string][]usage.AgentSpan{}
	for _, sp := range spans {
		if !since.IsZero() && sp.Kind == usage.SpanYou && sp.Sub == "question" && sp.Source == usage.SpanHook && sp.Start.Before(since) {
			continue
		}
		lanes[sp.Subagent] = append(lanes[sp.Subagent], sp)
	}
	for _, l := range lanes {
		s := usage.Split(usage.Flatten(l), since, until)
		t.Model += s.Model
		t.Machine += s.Machine
		t.Remote += s.Remote
		t.You += s.You
		t.Tool += s.Tool
	}
	return t
}

// syncTranscriptWithin reads the stored transcript of a session. missing tells that the session has no transcript.
func (c *Capture) syncTranscriptWithin(ctx context.Context, harness, session, final string) (ok, missing bool) {
	done := make(chan error, 1)
	c.inflight.Add(1)
	go func() {
		defer c.inflight.Done()
		done <- c.SyncTranscript(ctx, harness, session, final)
	}()
	select {
	case err := <-done:
		if err != nil {
			c.o.Log.DebugContext(ctx, "usage: sync transcript before an event", "err", err)
		}
		return err == nil, errors.Is(err, agentwire.ErrNoTranscript)
	case <-c.o.After(fillBudget):
		return false, false
	case <-ctx.Done():
		return false, false
	}
}
