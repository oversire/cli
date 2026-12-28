package transcript

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

const (
	// heldFor is the longest wait of a span for the tool span that holds it.
	heldFor = time.Hour
	// spanQueue is the most spans that wait for the next flush.
	spanQueue = 1024
	// adoptSlack is the clock slack between a command report or a hook call and the transcript times.
	adoptSlack = time.Second
)

// heldSpan is a hook or command span that waits for the tool span that holds it, until Until.
type heldSpan struct {
	Span  usage.AgentSpan `json:"span"`
	Until time.Time       `json:"until"`
}

// toolSpan is a closed transcript span that can hold a held span. Head is the tool name or the command head.
// CmdStart is the start of a command span that the store holds already as a child of this span.
type toolSpan struct {
	Span     usage.AgentSpan
	Head     string
	Refused  bool
	CmdStart time.Time
}

// AddSpans queues the spans of the hooks and of the commands, and wakes Run. It never blocks.
func (c *Capture) AddSpans(rows []usage.AgentSpan) {
	if len(rows) == 0 {
		return
	}
	c.qmu.Lock()
	full := len(c.spanQ)+len(rows) > spanQueue
	if !full {
		c.spanQ = append(c.spanQ, rows...)
	}
	c.qmu.Unlock()
	if full {
		c.o.Log.Warn("usage: the span queue is full; spans are dropped", "spans", len(rows))
		return
	}
	select {
	case c.spanWake <- struct{}{}:
	default:
	}
}

// AddYouSpans queues the waits on you of the hook calls. It never blocks.
func (c *Capture) AddYouSpans(spans []session.YouSpan) {
	rows := make([]usage.AgentSpan, len(spans))
	for i, s := range spans {
		rows[i] = usage.AgentSpan{ID: s.ID, Start: s.Start, End: s.End, Harness: s.Harness, Session: s.Session, Kind: usage.SpanYou,
			Sub: s.Sub, Name: s.Name, Approx: s.Approx, Source: usage.SpanHook, Subagent: s.Subagent, SubagentType: s.SubagentType}
	}
	c.AddSpans(rows)
}

// Report queues the span of a command that reports its own wait.
func (c *Capture) Report(r usage.AgentSpanReport) error {
	sp, err := c.reportRow(r)
	if err != nil {
		return err
	}
	c.AddSpans([]usage.AgentSpan{sp})
	return nil
}

// reportRow makes the span of a report. A remote wait on this machine is a machine span with no host.
func (c *Capture) reportRow(r usage.AgentSpanReport) (usage.AgentSpan, error) {
	name := strings.Join(strings.Fields(r.Name), " ")
	switch {
	case r.Harness == "" || r.Session == "":
		return usage.AgentSpan{}, errors.New("give the harness and the session")
	case r.Start.IsZero() || r.End.IsZero() || r.End.Before(r.Start):
		return usage.AgentSpan{}, errors.New("give a start and an end; the end must not be before the start")
	case r.Kind == "" || r.Sub == "":
		return usage.AgentSpan{}, errors.New("give the kind and the sub-kind")
	case name == "":
		return usage.AgentSpan{}, errors.New("give the name of the command")
	}
	kind, host := r.Kind, r.Host
	if kind == usage.SpanRemote && host != "" && strings.EqualFold(host, c.o.Machine) {
		kind, host = usage.SpanMachine, ""
	}
	sp := usage.AgentSpan{ID: "cmd:" + c.o.Machine + ":" + r.Session + ":" + strconv.FormatInt(r.Start.UnixMilli(), 10) + ":" + r.Sub,
		Start: r.Start, End: r.End, Machine: c.o.Machine, Harness: r.Harness, Session: r.Session, Kind: kind, Sub: r.Sub,
		Name: app.ClipWithEllipsis(name, 80), Host: host, Source: usage.SpanDaemon, Subagent: r.Subagent}
	return usage.NormalizeSpan(sp)
}

// flushSpans moves the queued spans. A question at the end of a turn goes to the store now. An approval and
// a command span wait in held for the tool span that holds them.
func (c *Capture) flushSpans(ctx context.Context) {
	c.qmu.Lock()
	q := c.spanQ
	c.spanQ = nil
	c.qmu.Unlock()
	if len(q) == 0 {
		return
	}
	until := c.o.Clock().Add(heldFor)
	c.hmu.Lock()
	defer c.hmu.Unlock()
	var now []usage.AgentSpan
	for _, sp := range q {
		sp.Machine = cmp.Or(sp.Machine, c.o.Machine)
		if sp.Kind == usage.SpanYou && sp.Sub == "question" {
			now = append(now, sp)
			continue
		}
		c.held = append(c.held, heldSpan{Span: sp, Until: until})
		c.heldDirty = true
	}
	c.writeOwn(ctx, now)
}

// writeOwn writes spans that no tool span holds, with the item of their session. A store error keeps them
// in held for the next scan. The caller holds hmu.
func (c *Capture) writeOwn(ctx context.Context, rows []usage.AgentSpan) bool {
	if len(rows) == 0 {
		return true
	}
	idx := c.index()
	out := make([]usage.AgentSpan, 0, len(rows))
	for _, sp := range rows {
		out = append(out, c.ownTie(sp, idx))
	}
	if err := c.writeSpans(ctx, out); err != nil {
		c.o.Log.WarnContext(ctx, "usage: write the hook spans", "err", err)
		at := c.o.Clock()
		for _, sp := range rows {
			c.held = append(c.held, heldSpan{Span: sp, Until: at})
		}
		c.heldDirty = true
		return false
	}
	return true
}

// ownTie sets the item of a span with the rules of itemTie and the book session.
func (c *Capture) ownTie(sp usage.AgentSpan, idx ledgerIndex) usage.AgentSpan {
	var s session.DaemonSession
	var inBook bool
	if c.o.Sessions != nil {
		s, inBook = c.o.Sessions.ByHarness(sp.Session)
	}
	var rec *session.TicketSession
	sp.Item, sp.Tie, rec = c.itemTie(tieInput{At: sp.Start, Cwd: s.Cwd, Branch: s.Branch, Session: s, InBook: inBook, Recs: idx[sp.Session]})
	var role string
	switch {
	case rec != nil:
		role = rec.Role
	case inBook:
		role = keyRole(s.Key)
	}
	if inBook {
		sp.Runtime, sp.Agent, sp.Repo = s.Runtime, s.Profile, repoOf(s.Cwd)
	}
	sp.Phase = Classify(PhaseInput{Subagent: sp.Subagent != "", AgentType: sp.SubagentType, Role: role})
	return sp
}

// writeSpans writes the rows that the store takes.
func (c *Capture) writeSpans(ctx context.Context, rows []usage.AgentSpan) error {
	return c.appendSpans(ctx, c.validSpans(ctx, rows))
}

// validSpans gives the rows that the store takes. A row that NormalizeSpan refuses is dropped with a log line.
func (c *Capture) validSpans(ctx context.Context, rows []usage.AgentSpan) []usage.AgentSpan {
	good := rows[:0:0]
	for _, r := range rows {
		if _, err := usage.NormalizeSpan(r); err != nil {
			c.o.Log.WarnContext(ctx, "usage: skip a span", "err", err)
			continue
		}
		good = append(good, r)
	}
	return good
}

// closedToolEvents gives the closed tool spans of a read, with the refusals as span ids.
func closedToolEvents(rows []usage.AgentSpan, refused map[string]bool) []toolSpan {
	var out []toolSpan
	for _, r := range rows {
		if r.Kind != usage.SpanModel {
			out = append(out, toolSpan{Span: r, Head: r.Name, Refused: refused[r.ID]})
		}
	}
	return out
}

// adoptLocked writes the held spans that a closed tool span holds. A store error keeps them held. The caller
// holds hmu.
func (c *Capture) adoptLocked(ctx context.Context, closed []toolSpan) {
	if len(closed) == 0 || len(c.held) == 0 {
		return
	}
	children, rest := c.adopt(closed, c.held)
	if len(children) == 0 {
		return
	}
	if err := c.writeSpans(ctx, children); err != nil {
		c.o.Log.WarnContext(ctx, "usage: write the held spans", "err", err)
		return
	}
	c.held, c.heldDirty = rest, true
}

// writeHeld puts the held spans into the tool spans that the store holds already (a read before the span came),
// then writes each span past its time limit with the item of its session. An approval keeps approx.
func (c *Capture) writeHeld(ctx context.Context) {
	c.hmu.Lock()
	defer c.hmu.Unlock()
	if len(c.held) == 0 {
		return
	}
	c.adoptLocked(ctx, c.storedTools(ctx))
	at := c.o.Clock()
	var due []usage.AgentSpan
	var keep []heldSpan
	for _, h := range c.held {
		if at.Before(h.Until) {
			keep = append(keep, h)
		} else {
			due = append(due, h.Span)
		}
	}
	if len(due) == 0 {
		return
	}
	c.held, c.heldDirty = keep, true
	c.writeOwn(ctx, due)
}

// storedTools reads the transcript spans of the store that overlap the held spans. The caller holds hmu.
func (c *Capture) storedTools(ctx context.Context) []toolSpan {
	var out []toolSpan
	for session, w := range heldWindows(c.held) {
		spans, _, _, err := c.o.Store.Spans(ctx, usage.SpanFilter{Session: session, Since: w.since.Add(-adoptSlack), Until: w.until.Add(adoptSlack)})
		if err != nil {
			c.o.Log.DebugContext(ctx, "usage: read the spans of a session", "err", err)
			continue
		}
		out = append(out, transcriptTools(spans)...)
	}
	return out
}

// timeWindow is a stretch of time.
type timeWindow struct{ since, until time.Time }

// heldWindows gives the time of the held spans of each session.
func heldWindows(held []heldSpan) map[string]timeWindow {
	by := map[string]timeWindow{}
	for _, h := range held {
		w, ok := by[h.Span.Session]
		if !ok || h.Span.Start.Before(w.since) {
			w.since = h.Span.Start
		}
		if !ok || h.Span.End.After(w.until) {
			w.until = h.Span.End
		}
		by[h.Span.Session] = w
	}
	return by
}

// transcriptTools gives the transcript tool spans of the stored spans of a session.
func transcriptTools(spans []usage.AgentSpan) []toolSpan {
	cmdStart := map[string]time.Time{}
	for _, sp := range spans {
		if sp.Source == usage.SpanDaemon && sp.Parent != "" {
			if t, ok := cmdStart[sp.Parent]; !ok || sp.Start.Before(t) {
				cmdStart[sp.Parent] = sp.Start
			}
		}
	}
	var out []toolSpan
	for _, sp := range spans {
		if sp.Source == usage.SpanTranscript && sp.Kind != usage.SpanModel {
			out = append(out, toolSpan{Span: sp, Head: sp.Name, CmdStart: cmdStart[sp.ID]})
		}
	}
	return out
}

// adopt puts each held span that lies inside a closed tool span of its session into that span: the span gets the
// parent, the agent, the phase and the item of the tool span, and is clipped to it. The smallest tool span wins.
// A command span needs a shell call of an oversire command. An approval needs the same agent. An approval ends
// exactly at the refusal of the call, or at the start of the approved oversire command.
func (c *Capture) adopt(closed []toolSpan, held []heldSpan) (children []usage.AgentSpan, rest []heldSpan) {
	if len(closed) == 0 || len(held) == 0 {
		return nil, held
	}
	pick, cmdStart := holders(closed, held)
	for i, h := range held {
		j := pick[i]
		if j < 0 {
			rest = append(rest, h)
			continue
		}
		s, ok := cmdStart[j]
		children = append(children, closed[j].child(h.Span, s, ok))
	}
	return children, rest
}

// holders gives the index of the tool span of each held span, or -1. It also gives the start of the first
// oversire command of each tool span.
func holders(closed []toolSpan, held []heldSpan) ([]int, map[int]time.Time) {
	pick := make([]int, len(held))
	cmdStart := map[int]time.Time{}
	for j, t := range closed {
		if !t.CmdStart.IsZero() {
			cmdStart[j] = t.CmdStart
		}
	}
	for i, h := range held {
		pick[i] = smallestHolder(closed, h.Span)
		if j := pick[i]; j >= 0 && h.Span.Source == usage.SpanDaemon {
			if s, ok := cmdStart[j]; !ok || h.Span.Start.Before(s) {
				cmdStart[j] = h.Span.Start
			}
		}
	}
	return pick, cmdStart
}

// smallestHolder gives the index of the shortest tool span that can hold sp, or -1.
func smallestHolder(closed []toolSpan, sp usage.AgentSpan) int {
	pick := -1
	for j, t := range closed {
		if t.holds(sp) && (pick < 0 || t.Span.End.Sub(t.Span.Start) < closed[pick].Span.End.Sub(closed[pick].Span.Start)) {
			pick = j
		}
	}
	return pick
}

// child gives sp as a span inside t. cmd is the start of the oversire command of t, when hasCmd.
func (t toolSpan) child(sp usage.AgentSpan, cmd time.Time, hasCmd bool) usage.AgentSpan {
	sp.Parent, sp.Subagent, sp.SubagentType, sp.Phase = t.Span.ID, t.Span.Subagent, t.Span.SubagentType, t.Span.Phase
	sp.Item, sp.ParentItem, sp.Tie = t.Span.Item, t.Span.ParentItem, t.Span.Tie
	sp.Runtime, sp.Agent, sp.Repo = t.Span.Runtime, t.Span.Agent, t.Span.Repo
	if sp.Start.Before(t.Span.Start) {
		sp.Start = t.Span.Start
	}
	if sp.End.After(t.Span.End) {
		sp.End = t.Span.End
	}
	if sp.Source == usage.SpanHook {
		if t.Refused {
			sp.End, sp.Approx = t.Span.End, false
		}
		if hasCmd && !cmd.Before(sp.Start) && !cmd.After(sp.End) {
			sp.End, sp.Approx = cmd, false
		}
	}
	if sp.End.Before(sp.Start) {
		sp.End = sp.Start
	}
	return sp
}

// holds tells if the tool span t can hold the held span sp.
func (t toolSpan) holds(sp usage.AgentSpan) bool {
	if t.Span.Session != sp.Session || t.Span.Kind == usage.SpanModel || t.Span.ID == sp.ID {
		return false
	}
	switch sp.Source {
	case usage.SpanDaemon:
		return t.holdsCommand(sp)
	case usage.SpanHook:
		return sp.Subagent == t.Span.Subagent && !sp.Start.Before(t.Span.Start.Add(-adoptSlack)) && sp.Start.Before(t.Span.End)
	}
	return false
}

// holdsCommand tells if the oversire command of the span sp ran in the shell call t.
func (t toolSpan) holdsCommand(sp usage.AgentSpan) bool {
	if t.Head != "oversire" && !strings.HasPrefix(t.Head, "oversire ") || sp.Subagent != "" && sp.Subagent != t.Span.Subagent {
		return false
	}
	inside := !sp.Start.Before(t.Span.Start.Add(-adoptSlack)) && !sp.End.After(t.Span.End.Add(adoptSlack))
	// A background shell gives a wait span at the end of the turn: the command waits inside that part only.
	overlap := t.Span.Sub == "background" && sp.Start.Before(t.Span.End) && sp.End.After(t.Span.Start)
	return inside || overlap
}
