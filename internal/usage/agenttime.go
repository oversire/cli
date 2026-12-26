package usage

import (
	"slices"
	"strings"
	"time"
)

// The time math turns the spans of one agent into pieces with one kind each, and adds them up. It has no I/O.
// A span inside another span takes that time from it. The wait on a subagent gives no time.

// Segment is a piece of the time of one agent with one kind. Span is the id of the span that gives the kind.
// Break marks a segment that Breaks cut.
type Segment struct {
	Start, End time.Time
	Kind       SpanKind
	Sub        string
	Span       string
	Item       string
	Tie        SpanTie
	Approx     bool
	Break      bool
}

// rank orders the counted kinds for the spans of the same depth: the higher rank wins. 0 is a kind that does not count.
func rank(k SpanKind) int {
	switch k {
	case SpanModel:
		return 1
	case SpanTool:
		return 2
	case SpanMachine:
		return 3
	case SpanRemote:
		return 4
	case SpanYou:
		return 5
	}
	return 0
}

// nest holds the counted spans of one agent, sorted by start with the longest first, each with its depth.
type nest struct {
	spans []AgentSpan
	depth []int
}

func newNest(spans []AgentSpan) nest {
	in := make([]AgentSpan, 0, len(spans))
	for _, s := range spans {
		if rank(s.Kind) > 0 && s.End.After(s.Start) {
			in = append(in, s)
		}
	}
	slices.SortStableFunc(in, func(a, b AgentSpan) int {
		if c := a.Start.Compare(b.Start); c != 0 {
			return c
		}
		if c := b.End.Compare(a.End); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return nest{in, depths(in)}
}

// better tells if span i gives the kind of a piece that spans i and j cover.
func (n nest) better(i, j int) bool {
	a, b := n.spans[i], n.spans[j]
	switch {
	case n.depth[i] != n.depth[j]:
		return n.depth[i] > n.depth[j]
	case rank(a.Kind) != rank(b.Kind):
		return rank(a.Kind) > rank(b.Kind)
	case !a.Start.Equal(b.Start):
		return a.Start.After(b.Start)
	case !a.End.Equal(b.End):
		return a.End.Before(b.End)
	}
	return a.ID < b.ID
}

// best gives the best of the spans, or -1 when there is none.
func (n nest) best(active []int) int {
	best := -1
	for _, i := range active {
		if best < 0 || n.better(i, best) {
			best = i
		}
	}
	return best
}

// Flatten cuts the spans of one agent (one session and one subagent) into segments, in time order.
// Each piece takes the kind of the deepest span that covers it. A span with a parent in the set, or inside another span,
// is deeper than the outer span. Between spans of the same depth: you > remote > machine > tool > model.
// A subagent span, a span of an unknown kind and a span with no length give no segment.
func Flatten(spans []AgentSpan) []Segment {
	n := newNest(spans)
	bounds := make([]time.Time, 0, 2*len(n.spans))
	for _, s := range n.spans {
		bounds = append(bounds, s.Start, s.End)
	}
	slices.SortFunc(bounds, time.Time.Compare)
	bounds = slices.CompactFunc(bounds, time.Time.Equal)

	var out []Segment
	var active []int
	next := 0
	for k := 0; k+1 < len(bounds); k++ {
		a, b := bounds[k], bounds[k+1]
		for next < len(n.spans) && !n.spans[next].Start.After(a) {
			active = append(active, next)
			next++
		}
		active = slices.DeleteFunc(active, func(i int) bool { return !n.spans[i].End.After(a) })
		best := n.best(active)
		if best < 0 {
			continue
		}
		s := n.spans[best]
		if last := len(out) - 1; last >= 0 && out[last].Span == s.ID && out[last].End.Equal(a) {
			out[last].End = b
			continue
		}
		out = append(out, Segment{Start: a, End: b, Kind: s.Kind, Sub: s.Sub, Span: s.ID, Item: s.Item, Tie: s.Tie, Approx: s.Approx})
	}
	return out
}

// depths gives, for each span of in (sorted by start, the longest first), the count of the other spans that hold it.
// A span with a parent in the set is at least one deeper than its parent.
func depths(in []AgentSpan) []int {
	d := make([]int, len(in))
	var open []int
	for i, s := range in {
		open = slices.DeleteFunc(open, func(j int) bool { return !in[j].End.After(s.Start) })
		for _, j := range open {
			o := in[j]
			if !o.End.Before(s.End) && (!o.Start.Equal(s.Start) || !o.End.Equal(s.End)) {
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
func Split(segs []Segment, since, until time.Time) AgentTimeSplit {
	var t AgentTimeSplit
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
func Waits(spans []AgentSpan) []AgentSpan {
	var out []AgentSpan
	for _, s := range spans {
		if s.Kind == SpanSubagent {
			out = append(out, s)
		}
	}
	return out
}
