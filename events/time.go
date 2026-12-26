package events

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/wire"
)

// ErrBadTimeQuery wraps each error that a bad query value of the time routes causes.
var ErrBadTimeQuery = errors.New("bad time query")

const (
	defaultSpanLimit = 500
	longestSpans     = 10
)

// phaseOrder is the order of the phase rows. Other values come after them, by name.
var phaseOrder = []wire.UsagePhase{wire.UsageOrchestration, wire.UsagePlan, wire.UsageSpecCheck, wire.UsageWork, wire.UsageReview, wire.UsageOther}

// TimeQuery is the query of GET /v1/items/{key}/time. Agent follows the agent filter of SpanFilter.
// Tree adds the sub-items, the items of an epic, and the untied spans of their sessions inside the window of each session.
// Wall adds the wall time. [Since, Until) clips the time; a zero bound is no bound.
type TimeQuery struct {
	Item         string
	Tree, Wall   bool
	Agent        string
	Since, Until time.Time
}

func badTime(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadTimeQuery, fmt.Sprintf(format, a...))
}

// ParseTimeQuery reads the key and the parameters tree, wall, agent, since and until (RFC 3339).
func ParseTimeQuery(key string, v url.Values) (TimeQuery, error) {
	q := TimeQuery{Item: event.UpperKey(key), Agent: strings.TrimSpace(v.Get("agent"))}
	if q.Item == "" {
		return q, badTime("%q is not an item key", key)
	}
	for name, dst := range map[string]*bool{"tree": &q.Tree, "wall": &q.Wall} {
		switch s := v.Get(name); s {
		case "", "0", "false":
		case "1", "true":
			*dst = true
		default:
			return q, badTime("%s %q is not 1 or 0", name, s)
		}
	}
	for name, dst := range map[string]*time.Time{"since": &q.Since, "until": &q.Until} {
		if s := v.Get(name); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				return q, badTime("%s %q is not an RFC 3339 time", name, s)
			}
			*dst = t.UTC()
		}
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until) {
		return q, badTime("since is not before until")
	}
	return q, nil
}

// itemKeys gives the key and, with tree, the items of the epic key (also more than one level down), sorted.
func (s *UsageStore) itemKeys(ctx context.Context, key string, tree bool) ([]string, error) {
	if !tree {
		return []string{key}, nil
	}
	ep, err := s.loadEpics(ctx)
	if err != nil {
		return nil, err
	}
	var members []string
	for _, m := range []map[string]string{ep.state, ep.links} {
		for item := range m {
			if item != key && ep.of(item, "") == key && !slices.Contains(members, item) {
				members = append(members, item)
			}
		}
	}
	slices.Sort(members)
	return append([]string{key}, members...), nil
}

// Time gives the agent time of an item: the split, the phases, the lanes, the items, the commands, the waits on you
// and the longest spans. With q.Wall it adds the wall time.
func (s *UsageStore) Time(ctx context.Context, q TimeQuery) (wire.AgentTimePage, error) {
	key := event.UpperKey(q.Item)
	if key == "" {
		return wire.AgentTimePage{}, badTime("%q is not an item key", q.Item)
	}
	keys, err := s.itemKeys(ctx, key, q.Tree)
	if err != nil {
		return wire.AgentTimePage{}, err
	}
	spans, _, _, err := s.Spans(ctx, SpanFilter{Items: keys, Tree: q.Tree, Agent: q.Agent, Since: q.Since, Until: q.Until})
	if err == nil && q.Tree {
		spans, err = s.untied(ctx, spans, keys, q)
	}
	if err != nil {
		return wire.AgentTimePage{}, err
	}
	return newTimeFold(spans, q.Since, q.Until).page(key, q.Tree, q.Wall), nil
}

// untied adds the spans with no item and no parent item of the sessions in spans, when they overlap the window of their
// session (see sessionWindows). They make the row "" (not tied).
func (s *UsageStore) untied(ctx context.Context, spans []wire.AgentSpan, keys []string, q TimeQuery) ([]wire.AgentSpan, error) {
	windows, err := s.sessionWindows(ctx, spans, keys)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(spans))
	var sessions []string
	for _, sp := range spans {
		ids[sp.ID] = true
		if !slices.Contains(sessions, sp.Session) {
			sessions = append(sessions, sp.Session)
		}
	}
	for _, session := range sessions {
		w := windows[session]
		rows, _, _, err := s.Spans(ctx, SpanFilter{Session: session, Agent: q.Agent, Since: q.Since, Until: q.Until})
		if err != nil {
			return nil, err
		}
		for _, sp := range rows {
			if sp.Item == "" && sp.ParentItem == "" && !ids[sp.ID] && !sp.Start.After(w[1]) && !sp.End.Before(w[0]) {
				spans = append(spans, sp)
			}
		}
	}
	return spans, nil
}

// sessionWindows gives, for each session of spans, the time from the first start to the last end of its spans.
// The agent rows of the session (actor "<harness> <session>") with item or parent_item in keys extend it.
func (s *UsageStore) sessionWindows(ctx context.Context, spans []wire.AgentSpan, keys []string) (map[string][2]time.Time, error) {
	windows := map[string][2]time.Time{}
	actors := map[string]string{}
	for _, sp := range spans {
		w, ok := windows[sp.Session]
		if !ok || sp.Start.Before(w[0]) {
			w[0] = sp.Start
		}
		if !ok || sp.End.After(w[1]) {
			w[1] = sp.End
		}
		windows[sp.Session] = w
		actors[sp.Harness+" "+sp.Session] = sp.Session
	}
	if len(actors) == 0 || len(keys) == 0 {
		return windows, nil
	}
	return windows, s.widenByActions(ctx, windows, actors, keys)
}

// widenByActions widens each window with the agent rows of its actor that have an item or a parent item in keys.
// actors maps an actor to its session.
func (s *UsageStore) widenByActions(ctx context.Context, windows map[string][2]time.Time, actors map[string]string, keys []string) error {
	args := make([]any, 0, len(actors)+2*len(keys))
	for a := range actors {
		args = append(args, a)
	}
	for range 2 {
		for _, k := range keys {
			args = append(args, k)
		}
	}
	in := func(n int) string { return "(?" + strings.Repeat(", ?", n-1) + ")" }
	rows, err := s.core.Read(ctx).QueryContext(ctx, "SELECT actor, MIN(at), MAX(at) FROM events WHERE actor_type = 'agent' AND actor IN "+
		in(len(actors))+" AND (item IN "+in(len(keys))+" OR parent_item IN "+in(len(keys))+") GROUP BY actor", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var actor string
		var first, last int64
		if err := rows.Scan(&actor, &first, &last); err != nil {
			return err
		}
		session := actors[actor]
		w := windows[session]
		if t := time.UnixMilli(first).UTC(); t.Before(w[0]) {
			w[0] = t
		}
		if t := time.UnixMilli(last).UTC(); t.After(w[1]) {
			w[1] = t
		}
		windows[session] = w
	}
	return rows.Err()
}

// ItemSpans gives one page of the spans of the item in start order, with next and more. The default limit is 500.
// f.Tree adds the sub-items and the items of an epic. A page holds the rows after the seq f.After, so two pages are not one start order.
func (s *UsageStore) ItemSpans(ctx context.Context, key string, f SpanFilter) (wire.AgentSpanPage, error) {
	k := event.UpperKey(key)
	if k == "" {
		return wire.AgentSpanPage{}, badTime("%q is not an item key", key)
	}
	keys, err := s.itemKeys(ctx, k, f.Tree)
	if err != nil {
		return wire.AgentSpanPage{}, err
	}
	f.Items, f.Session = keys, ""
	if f.Limit <= 0 {
		f.Limit = defaultSpanLimit
	}
	spans, next, more, err := s.Spans(ctx, f)
	if err != nil {
		return wire.AgentSpanPage{}, err
	}
	if spans == nil {
		spans = []wire.AgentSpan{}
	}
	return wire.AgentSpanPage{Spans: spans, Next: next, More: more}, nil
}

// timeLane is the spans of one agent and their flat segments.
type timeLane struct {
	session, subagent string
	spans             []wire.AgentSpan
	segs              []usage.Segment
}

// timeFold holds the spans of one read and their segments, clipped to the window.
type timeFold struct {
	spans []wire.AgentSpan
	byID  map[string]wire.AgentSpan
	lanes []*timeLane
	segs  []usage.Segment
}

// rowKey is the item row of a span: its item, else its parent item, else "" (not tied).
func rowKey(s wire.AgentSpan) string {
	if s.Item != "" {
		return s.Item
	}
	return s.ParentItem
}

func newTimeFold(spans []wire.AgentSpan, since, until time.Time) *timeFold {
	f := &timeFold{spans: spans, byID: make(map[string]wire.AgentSpan, len(spans))}
	index := map[[2]string]*timeLane{}
	for _, s := range spans {
		f.byID[s.ID] = s
		k := [2]string{s.Session, s.Subagent}
		l := index[k]
		if l == nil {
			l = &timeLane{session: s.Session, subagent: s.Subagent}
			index[k] = l
			f.lanes = append(f.lanes, l)
		}
		l.spans = append(l.spans, s)
	}
	for _, l := range f.lanes {
		for _, g := range usage.Flatten(l.spans) {
			if !since.IsZero() && g.Start.Before(since) {
				g.Start = since
			}
			if !until.IsZero() && g.End.After(until) {
				g.End = until
			}
			if !g.End.After(g.Start) {
				continue
			}
			g.Item = rowKey(f.byID[g.Span])
			l.segs = append(l.segs, g)
		}
		f.segs = append(f.segs, l.segs...)
	}
	return f
}

func ms(g usage.Segment) int64 { return g.End.Sub(g.Start).Milliseconds() }

// bounds gives the first start and the last end of the segments.
func bounds(segs []usage.Segment) (first, last time.Time) {
	for _, g := range segs {
		if first.IsZero() || g.Start.Before(first) {
			first = g.Start
		}
		if g.End.After(last) {
			last = g.End
		}
	}
	return first, last
}

// weights adds ms to keys and gives the key with the most ms; a tie goes to the key that came first.
type weights struct {
	keys []string
	ms   map[string]int64
}

func (w *weights) add(k string, n int64) {
	if w.ms == nil {
		w.ms = map[string]int64{}
	}
	if _, ok := w.ms[k]; !ok {
		w.keys = append(w.keys, k)
	}
	w.ms[k] += n
}

func (w *weights) top() string {
	best, most := "", int64(-1)
	for _, k := range w.keys {
		if w.ms[k] > most {
			best, most = k, w.ms[k]
		}
	}
	return best
}

func (f *timeFold) phase(g usage.Segment) wire.UsagePhase {
	if p := f.byID[g.Span].Phase; p != "" {
		return p
	}
	return wire.UsageOther
}

func (f *timeFold) page(key string, tree, wall bool) wire.AgentTimePage {
	p := wire.AgentTimePage{Key: key, Total: usage.Split(f.segs, time.Time{}, time.Time{}), Machine: []wire.AgentTimeSub{},
		Remote: []wire.AgentTimeSub{}}
	p.First, p.Last = bounds(f.segs)
	p.ActiveMs = usage.Union(f.segs)
	if !p.First.IsZero() {
		p.OpenMs = p.Last.Sub(p.First).Milliseconds()
	}
	p.IdleMs = max(p.OpenMs-p.ActiveMs, 0)
	for _, g := range f.segs {
		if g.Approx && g.Kind == wire.SpanYou {
			p.ApproxMs += ms(g)
		}
	}
	p.Phases = f.phases()
	p.Items = f.items(key, tree)
	p.Agents = f.agents()
	p.Machine, p.Remote = f.subs(wire.SpanMachine), f.subs(wire.SpanRemote)
	p.Longest = f.longest()
	p.Waits = wire.AgentTimeWaits{Approvals: usage.Stats(f.spans, wire.SpanYou, "approval"),
		Questions: usage.Stats(f.spans, wire.SpanYou, "question")}
	if r := usage.Stats(f.spans, wire.SpanRemote, "review"); r.Count > 0 {
		p.Waits.Reviews = &r
	}
	if wall {
		lanes := make([]usage.AgentLane, len(f.lanes))
		for i, l := range f.lanes {
			lanes[i] = usage.AgentLane{Session: l.session, Subagent: l.subagent, Segs: l.segs}
		}
		w, items := usage.Wall(lanes, p.First, p.Last)
		p.Wall = &w
		for i := range p.Items {
			iw := items[p.Items[i].Item]
			p.Items[i].WallMs, p.Items[i].AloneMs = iw.WallMs, iw.AloneMs
		}
	}
	return p
}

func (f *timeFold) phases() []wire.AgentTimePhase {
	split := map[wire.UsagePhase]*wire.AgentTimeSplit{}
	for _, g := range f.segs {
		ph := f.phase(g)
		if split[ph] == nil {
			split[ph] = &wire.AgentTimeSplit{}
		}
		split[ph].Add(g.Kind, ms(g))
	}
	out := []wire.AgentTimePhase{}
	for ph, t := range split {
		if !t.IsZero() {
			out = append(out, wire.AgentTimePhase{Phase: ph, Time: *t})
		}
	}
	rank := func(ph wire.UsagePhase) int {
		if i := slices.Index(phaseOrder, ph); i >= 0 {
			return i
		}
		return len(phaseOrder)
	}
	slices.SortFunc(out, func(a, b wire.AgentTimePhase) int {
		if c := rank(a.Phase) - rank(b.Phase); c != 0 {
			return c
		}
		return strings.Compare(string(a.Phase), string(b.Phase))
	})
	return out
}

func (f *timeFold) items(key string, tree bool) []wire.AgentTimeItem {
	byItem := map[string][]usage.Segment{}
	var order []string
	for _, g := range f.segs {
		if _, ok := byItem[g.Item]; !ok {
			order = append(order, g.Item)
		}
		byItem[g.Item] = append(byItem[g.Item], g)
	}
	if !tree && len(order) == 0 {
		order = []string{key}
	}
	out := make([]wire.AgentTimeItem, 0, len(order))
	for _, item := range order {
		segs := byItem[item]
		row := wire.AgentTimeItem{Item: item, Time: usage.Split(segs, time.Time{}, time.Time{}), ActiveMs: usage.Union(segs)}
		row.First, row.Last = bounds(segs)
		if !row.First.IsZero() {
			row.OpenMs = row.Last.Sub(row.First).Milliseconds()
		}
		var ties weights
		for _, g := range segs {
			ties.add(string(g.Tie), ms(g))
		}
		row.Tie = wire.SpanTie(ties.top())
		out = append(out, row)
	}
	slices.SortStableFunc(out, func(a, b wire.AgentTimeItem) int {
		switch {
		case (a.Item == "") != (b.Item == ""):
			if a.Item == "" {
				return 1
			}
			return -1
		case !a.First.Equal(b.First):
			return a.First.Compare(b.First)
		}
		return strings.Compare(a.Item, b.Item)
	})
	return out
}

func (f *timeFold) agents() []wire.AgentTimeAgent {
	out := make([]wire.AgentTimeAgent, 0, len(f.lanes))
	for _, l := range f.lanes {
		a := wire.AgentTimeAgent{Session: l.session, Subagent: l.subagent, Time: usage.Split(l.segs, time.Time{}, time.Time{}),
			Spans: len(l.spans)}
		var models, items, phases weights
		for _, g := range l.segs {
			s := f.byID[g.Span]
			models.add(s.Model, ms(g))
			items.add(g.Item, ms(g))
			phases.add(string(f.phase(g)), ms(g))
		}
		a.First, a.Last = bounds(l.segs)
		if len(l.segs) == 0 {
			// A lane with only waits on a subagent: its spans give the values.
			for _, s := range l.spans {
				models.add(s.Model, 0)
				items.add(rowKey(s), 0)
				phases.add(string(s.Phase), 0)
				if a.First.IsZero() || s.Start.Before(a.First) {
					a.First = s.Start
				}
				if s.End.After(a.Last) {
					a.Last = s.End
				}
			}
		}
		a.Model, a.Item, a.Phase = models.top(), items.top(), wire.UsagePhase(phases.top())
		if a.Phase == "" {
			a.Phase = wire.UsageOther
		}
		for _, s := range l.spans {
			if s.SubagentType != "" {
				a.SubagentType = s.SubagentType
				break
			}
		}
		out = append(out, a)
	}
	slices.SortStableFunc(out, func(a, b wire.AgentTimeAgent) int {
		if c := a.First.Compare(b.First); c != 0 {
			return c
		}
		if c := strings.Compare(a.Session, b.Session); c != 0 {
			return c
		}
		return strings.Compare(a.Subagent, b.Subagent)
	})
	return out
}

// subs gives the rows of Machine by command or Remote by source: the ms of each sub-kind and host, the longest first.
func (f *timeFold) subs(kind wire.SpanKind) []wire.AgentTimeSub {
	index := map[[2]string]int{}
	out := []wire.AgentTimeSub{}
	for _, g := range f.segs {
		if g.Kind != kind {
			continue
		}
		k := [2]string{g.Sub, f.byID[g.Span].Host}
		i, ok := index[k]
		if !ok {
			i = len(out)
			index[k] = i
			out = append(out, wire.AgentTimeSub{Sub: k[0], Host: k[1]})
		}
		out[i].Ms += ms(g)
	}
	slices.SortStableFunc(out, func(a, b wire.AgentTimeSub) int {
		switch {
		case a.Ms != b.Ms:
			if a.Ms > b.Ms {
				return -1
			}
			return 1
		case a.Sub != b.Sub:
			return strings.Compare(a.Sub, b.Sub)
		}
		return strings.Compare(a.Host, b.Host)
	})
	return out
}

func counted(k wire.SpanKind) bool {
	switch k {
	case wire.SpanModel, wire.SpanMachine, wire.SpanRemote, wire.SpanYou, wire.SpanTool:
		return true
	}
	return false
}

// leafSpans gives the counted spans of one lane that hold no other span.
func leafSpans(spans []wire.AgentSpan) []wire.AgentSpan {
	var in []wire.AgentSpan
	parents := map[string]bool{}
	for _, s := range spans {
		if counted(s.Kind) {
			in = append(in, s)
			if s.Parent != "" {
				parents[s.Parent] = true
			}
		}
	}
	slices.SortStableFunc(in, func(a, b wire.AgentSpan) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		return b.End.Compare(a.End)
	})
	var leaves []wire.AgentSpan
	for i, s := range in {
		held := parents[s.ID]
		for j := i + 1; !held && j < len(in) && !in[j].Start.After(s.End); j++ {
			o := in[j]
			held = o.End.After(o.Start) && !o.End.After(s.End) && !(o.Start.Equal(s.Start) && o.End.Equal(s.End))
		}
		if !held {
			leaves = append(leaves, s)
		}
	}
	return leaves
}

// longest gives the longest spans that hold no other span of their agent, the longest first. A span holds another span
// when it covers it (the same interval does not count) or when the other span names it as its parent.
func (f *timeFold) longest() []wire.AgentSpan {
	var leaves []wire.AgentSpan
	for _, l := range f.lanes {
		leaves = append(leaves, leafSpans(l.spans)...)
	}
	slices.SortStableFunc(leaves, func(a, b wire.AgentSpan) int {
		da, db := a.End.Sub(a.Start), b.End.Sub(b.Start)
		switch {
		case da != db:
			if da > db {
				return -1
			}
			return 1
		case !a.Start.Equal(b.Start):
			return a.Start.Compare(b.Start)
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(leaves) > longestSpans {
		leaves = leaves[:longestSpans]
	}
	if leaves == nil {
		leaves = []wire.AgentSpan{}
	}
	return leaves
}
