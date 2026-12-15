package agenttime

import (
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func seg(item string, kind wire.SpanKind, from, to time.Duration) Segment {
	return Segment{Start: t0.Add(from), End: t0.Add(to), Kind: kind, Item: item}
}

func TestWallSplitsEachSecond(t *testing.T) {
	s := time.Second
	a := AgentLane{Session: "s1", Segs: []Segment{seg("K-1", wire.SpanModel, 0, 10*s), seg("K-1", wire.SpanTool, 10*s, 20*s)}}
	b := AgentLane{Session: "s2", Segs: []Segment{seg("K-2", wire.SpanMachine, 0, 10*s)}}
	w, items := Wall([]AgentLane{a, b}, t0, t0.Add(20*s))
	if w.AgentMs != 30000 || w.WallMs != 20000 || w.Parallel != 1.5 || w.IdleMs != 0 {
		t.Fatalf("%+v", w)
	}
	if w.Time != (wire.AgentTimeSplit{Model: 5000, Machine: 5000, Tool: 10000}) {
		t.Fatalf("time %+v", w.Time)
	}
	if items["K-1"] != (ItemWall{WallMs: 15000, AloneMs: 10000}) || items["K-2"] != (ItemWall{WallMs: 5000}) {
		t.Fatalf("items %+v", items)
	}
	if len(w.AtWork) != 2 || w.AtWork[0].Agents != 2 || w.AtWork[1].Agents != 1 {
		t.Fatalf("at work %+v", w.AtWork)
	}
}

func TestWallSharesAddUp(t *testing.T) {
	ms := time.Millisecond
	lanes := []AgentLane{
		{Session: "a", Segs: []Segment{seg("K-1", wire.SpanModel, 0, 10*ms)}},
		{Session: "b", Segs: []Segment{seg("K-2", wire.SpanModel, 0, 10*ms)}},
		{Session: "c", Segs: []Segment{seg("K-3", wire.SpanModel, 0, 10*ms)}},
	}
	w, items := Wall(lanes, time.Time{}, time.Time{})
	if w.Time.Active() != w.WallMs || items["K-1"].WallMs+items["K-2"].WallMs+items["K-3"].WallMs != 10 {
		t.Fatalf("%+v %+v", w, items)
	}
}

func TestWallBlockedOnlyWhenAllWait(t *testing.T) {
	s := time.Second
	a := AgentLane{Session: "a", Segs: []Segment{seg("K-1", wire.SpanYou, 0, 20*s)}}
	b := AgentLane{Session: "b", Segs: []Segment{seg("K-1", wire.SpanTool, 0, 10*s), seg("K-1", wire.SpanYou, 10*s, 20*s)}}
	w, _ := Wall([]AgentLane{a, b}, time.Time{}, time.Time{})
	if w.BlockedMs != 10000 {
		t.Fatalf("blocked %d", w.BlockedMs)
	}
	if len(w.AtWork) != 2 || w.AtWork[0].Blocked || !w.AtWork[1].Blocked {
		t.Fatalf("%+v", w.AtWork)
	}
}

func TestWallIdle(t *testing.T) {
	s := time.Second
	a := AgentLane{Session: "a", Segs: []Segment{seg("K-1", wire.SpanModel, 0, 10*s), seg("K-1", wire.SpanModel, 50*s, 60*s)}}
	w, _ := Wall([]AgentLane{a}, t0, t0.Add(60*s))
	if w.WallMs != 20000 || w.IdleMs != 40000 || w.Time.Active() != 20000 {
		t.Fatalf("%+v", w)
	}
	if len(w.AtWork) != 3 || w.AtWork[1].Agents != 0 || w.AtWork[1].End.Sub(w.AtWork[1].Start) != 40*s {
		t.Fatalf("%+v", w.AtWork)
	}
}

func TestUnionCountsOnce(t *testing.T) {
	s := time.Second
	segs := []Segment{seg("", wire.SpanModel, 5*s, 15*s), seg("", wire.SpanTool, 0, 10*s), seg("", wire.SpanTool, 20*s, 21*s)}
	if got := Union(segs); got != 16000 {
		t.Fatalf("%d", got)
	}
	if Union(nil) != 0 {
		t.Fatal("no segments")
	}
}

func TestBreaksCutLongSegments(t *testing.T) {
	long := seg("", wire.SpanYou, 0, 50*time.Minute)
	short := seg("", wire.SpanYou, time.Hour, time.Hour+29*time.Minute)
	got := Breaks([]Segment{long, short}, 30*time.Minute)
	if !got[0].Break || got[0].End.Sub(got[0].Start) != 30*time.Minute {
		t.Fatalf("long %+v", got[0])
	}
	if got[1].Break || got[1] != short {
		t.Fatalf("short %+v", got[1])
	}
	if long.Break {
		t.Fatal("Breaks changed its input")
	}
}

func TestStatsMedian(t *testing.T) {
	ask := func(id string, secs int, name string) wire.AgentSpan {
		s := span(id, wire.SpanYou, 0, time.Duration(secs)*time.Second)
		s.Sub, s.Name = "approval", name
		return s
	}
	spans := []wire.AgentSpan{ask("h:a", 1, "Read"), ask("h:b", 15, "Bash"), ask("h:c", 3, "Edit"), span("x:m", wire.SpanModel, 0, time.Hour)}
	got := Stats(spans, wire.SpanYou, "approval")
	want := wire.AgentWaitStats{Count: 3, TotalMs: 19000, MedianMs: 3000, LongestMs: 15000, LongestName: "Bash"}
	if got != want {
		t.Fatalf("%+v", got)
	}
	if got := Stats(spans[:2], wire.SpanYou, "approval"); got.MedianMs != 8000 {
		t.Fatalf("even %+v", got)
	}
	if got := Stats(spans, wire.SpanYou, "question"); got != (wire.AgentWaitStats{}) {
		t.Fatalf("none %+v", got)
	}
}
