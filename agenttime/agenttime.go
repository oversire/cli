// Package agenttime turns the spans of one agent into pieces with one kind each, and adds them up.
// It has no I/O. A span inside another span takes that time from it. The wait on a subagent gives no time.
package agenttime

import (
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/wire"
)

// Segment is a piece of the time of one agent with one kind. Span is the id of the span that gives the kind.
// Break marks a segment that Breaks cut.
type Segment struct {
	Start, End time.Time
	Kind       wire.SpanKind
	Sub        string
	Span       string
	Item       string
	Tie        wire.SpanTie
	Approx     bool
	Break      bool
}

// rank orders the counted kinds for the spans of the same depth: the higher rank wins.
var rank = map[wire.SpanKind]int{wire.SpanModel: 1, wire.SpanTool: 2, wire.SpanMachine: 3, wire.SpanRemote: 4, wire.SpanYou: 5}

// Flatten cuts the spans of one agent (one session and one subagent) into segments, in time order.
// Each piece takes the kind of the deepest span that covers it. A span with a parent in the set, or inside another span,
// is deeper than the outer span. Between spans of the same depth: you > remote > machine > tool > model.
// A subagent span, a span of an unknown kind and a span with no length give no segment.
func Flatten(spans []wire.AgentSpan) []Segment {
	in := make([]wire.AgentSpan, 0, len(spans))
	for _, s := range spans {
		if rank[s.Kind] > 0 && s.End.After(s.Start) {
			in = append(in, s)
		}
	}
	if len(in) == 0 {
		return nil
	}
	slices.SortStableFunc(in, func(a, b wire.AgentSpan) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		if c := b.End.Compare(a.End); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	depth := depths(in)
	better := func(i, j int) bool {
		a, b := in[i], in[j]
		switch {
		case depth[i] != depth[j]:
			return depth[i] > depth[j]
		case rank[a.Kind] != rank[b.Kind]:
			return rank[a.Kind] > rank[b.Kind]
		case !a.Start.Equal(b.Start):
			return a.Start.After(b.Start)
		case !a.End.Equal(b.End):
			return a.End.Before(b.End)
		}
		return a.ID < b.ID
	}

	bounds := make([]time.Time, 0, 2*len(in))
	for _, s := range in {
		bounds = append(bounds, s.Start, s.End)
	}
	slices.SortFunc(bounds, time.Time.Compare)
	bounds = slices.CompactFunc(bounds, time.Time.Equal)

	var out []Segment
	var active []int
	next := 0
	for k := 0; k+1 < len(bounds); k++ {
		a, b := bounds[k], bounds[k+1]
		for next < len(in) && !in[next].Start.After(a) {
			active = append(active, next)
			next++
		}
		active = slices.DeleteFunc(active, func(i int) bool { return !in[i].End.After(a) })
		best := -1
		for _, i := range active {
			if best < 0 || better(i, best) {
				best = i
			}
		}
		if best < 0 {
			continue
		}
		s := in[best]
		if n := len(out); n > 0 && out[n-1].Span == s.ID && out[n-1].End.Equal(a) {
			out[n-1].End = b
			continue
		}
		out = append(out, Segment{Start: a, End: b, Kind: s.Kind, Sub: s.Sub, Span: s.ID, Item: s.Item, Tie: s.Tie, Approx: s.Approx})
	}
	return out
}

// depths gives, for each span of in (sorted by start, the longest first), the count of the other spans that hold it.
// A span with a parent in the set is at least one deeper than its parent.
func depths(in []wire.AgentSpan) []int {
	d := make([]int, len(in))
	var open []int
	for i, s := range in {
		open = slices.DeleteFunc(open, func(j int) bool { return !in[j].End.After(s.Start) })
		for _, j := range open {
			o := in[j]
			if !o.End.Before(s.End) && !(o.Start.Equal(s.Start) && o.End.Equal(s.End)) {
				d[i]++
			}
		}
		open = append(open, i)
	}
	index := make(map[string]int, len(in))
	for i, s := range in {
		index[s.ID] = i
	}
	// A parent chain is short; the pass limit stops a cycle.
	for range len(in) {
		changed := false
		for i, s := range in {
			if p, ok := index[s.Parent]; ok && p != i && d[i] <= d[p] {
				d[i], changed = d[p]+1, true
			}
		}
		if !changed {
			break
		}
	}
	return d
}

// Split adds the length of each segment inside [since, until) to its kind, in ms. A zero bound is no bound.
func Split(segs []Segment, since, until time.Time) wire.AgentTimeSplit {
	var t wire.AgentTimeSplit
	for _, g := range segs {
		a, b := g.Start, g.End
		if !since.IsZero() && a.Before(since) {
			a = since
		}
		if !until.IsZero() && b.After(until) {
			b = until
		}
		if b.After(a) {
			t.Add(g.Kind, b.Sub(a).Milliseconds())
		}
	}
	return t
}

// Waits gives the subagent spans: the waits on a subagent, which count as no time.
func Waits(spans []wire.AgentSpan) []wire.AgentSpan {
	var out []wire.AgentSpan
	for _, s := range spans {
		if s.Kind == wire.SpanSubagent {
			out = append(out, s)
		}
	}
	return out
}
