package usage

import (
	"slices"
	"time"
)

// AgentLane is the flat time of one agent: the main session (Subagent "") or one subagent.
// Segs are in time order and do not overlap, as Flatten gives them.
type AgentLane struct {
	Session, Subagent string
	Segs              []Segment
}

// ItemWall is the wall time of one item: its share of the wall clock, and the time when its agent was the only one at work.
type ItemWall struct {
	WallMs, AloneMs int64
}

// Wall counts each millisecond once. When n agents are at work, each gets 1/n of the piece, on its kind and on the item
// of its segment. A remainder of a piece goes to the first lanes, one ms each, so the shares add up to the wall time.
// open and close are the bounds of the open range; a zero bound adds nothing.
func Wall(lanes []AgentLane, open, close time.Time) (AgentTimeWall, map[string]ItemWall) {
	c := wallClock{wall: AgentTimeWall{AtWork: []AgentAtWork{}}, items: map[string]ItemWall{}}
	var bounds []time.Time
	for _, l := range lanes {
		for _, g := range l.Segs {
			bounds = append(bounds, g.Start, g.End)
			c.wall.AgentMs += g.End.Sub(g.Start).Milliseconds()
		}
	}
	for _, b := range []time.Time{open, close} {
		if !b.IsZero() {
			bounds = append(bounds, b)
		}
	}
	slices.SortFunc(bounds, time.Time.Compare)
	bounds = slices.CompactFunc(bounds, time.Time.Equal)

	next := make([]int, len(lanes))
	var at []Segment
	for k := 0; k+1 < len(bounds); k++ {
		a, b := bounds[k], bounds[k+1]
		at = at[:0]
		for i, l := range lanes {
			for next[i] < len(l.Segs) && !l.Segs[next[i]].End.After(a) {
				next[i]++
			}
			if next[i] < len(l.Segs) && !l.Segs[next[i]].Start.After(a) {
				at = append(at, l.Segs[next[i]])
			}
		}
		c.add(a, b, at)
	}
	w := c.wall
	if !open.IsZero() && !close.IsZero() {
		w.IdleMs = max(close.Sub(open).Milliseconds()-w.WallMs, 0)
	}
	if w.WallMs > 0 {
		w.Parallel = float64(w.AgentMs) / float64(w.WallMs)
	}
	return w, c.items
}

// wallClock adds up the pieces of the wall time, in time order.
type wallClock struct {
	wall  AgentTimeWall
	items map[string]ItemWall
}

// add counts the piece from a to b. at holds the segment of each agent that is at work in the piece.
func (c *wallClock) add(a, b time.Time, at []Segment) {
	n := len(at)
	blocked := n > 0 && !slices.ContainsFunc(at, func(g Segment) bool { return g.Kind != SpanYou })
	if n > 0 {
		ms := b.Sub(a).Milliseconds()
		c.wall.WallMs += ms
		c.share(ms, at)
		if blocked {
			c.wall.BlockedMs += ms
		}
	}
	w := &c.wall
	if last := len(w.AtWork) - 1; last >= 0 && w.AtWork[last].Agents == n && w.AtWork[last].Blocked == blocked && w.AtWork[last].End.Equal(a) {
		w.AtWork[last].End = b
	} else {
		w.AtWork = append(w.AtWork, AgentAtWork{Start: a, End: b, Agents: n, Blocked: blocked})
	}
}

// share gives each segment of at its part of the ms of one piece.
func (c *wallClock) share(ms int64, at []Segment) {
	n := int64(len(at))
	part, rest := ms/n, ms%n
	for j, g := range at {
		s := part
		if int64(j) < rest {
			s++
		}
		c.wall.Time.Add(g.Kind, s)
		iw := c.items[g.Item]
		iw.WallMs += s
		if n == 1 {
			iw.AloneMs += ms
		}
		c.items[g.Item] = iw
	}
}

// Union is the time that at least one segment covers: each millisecond once.
func Union(segs []Segment) int64 {
	s := slices.Clone(segs)
	slices.SortFunc(s, func(a, b Segment) int { return a.Start.Compare(b.Start) })
	var total int64
	var start, end time.Time
	for i, g := range s {
		if i > 0 && !g.Start.After(end) {
			if g.End.After(end) {
				end = g.End
			}
			continue
		}
		if i > 0 {
			total += end.Sub(start).Milliseconds()
		}
		start, end = g.Start, g.End
	}
	if len(s) > 0 {
		total += end.Sub(start).Milliseconds()
	}
	return total
}

// Breaks cuts each segment longer than limit to limit and marks it Break. The lanes show a break mark in its place;
// the math uses the real length.
func Breaks(segs []Segment, limit time.Duration) []Segment {
	out := make([]Segment, len(segs))
	for i, g := range segs {
		if g.End.Sub(g.Start) > limit {
			g.End, g.Break = g.Start.Add(limit), true
		}
		out[i] = g
	}
	return out
}

// Stats counts the spans of one kind and one sub-kind by their own length: count, sum, median and the longest.
// With an even count, the median is the mean of the two middle values, rounded down.
func Stats(spans []AgentSpan, kind SpanKind, sub string) AgentWaitStats {
	var st AgentWaitStats
	var lens []int64
	for _, s := range spans {
		if s.Kind != kind || s.Sub != sub {
			continue
		}
		d := s.End.Sub(s.Start).Milliseconds()
		lens = append(lens, d)
		st.Count++
		st.TotalMs += d
		if st.Count == 1 || d > st.LongestMs {
			st.LongestMs, st.LongestName = d, s.Name
		}
	}
	if n := len(lens); n > 0 {
		slices.Sort(lens)
		st.MedianMs = lens[n/2]
		if n%2 == 0 {
			st.MedianMs = (lens[n/2-1] + lens[n/2]) / 2
		}
	}
	return st
}
