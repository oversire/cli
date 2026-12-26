package agentaccount

import (
	"testing"
	"time"
)

func TestFullAtRisingUse(t *testing.T) {
	at := func(hm string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", "2026-12-13 "+hm)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	reset := at("12:00")
	rising := []sample{{At: at("10:00"), Used: 70}, {At: at("10:20"), Used: 80}}
	// 0.5% each minute: 20% more takes 40 min.
	if got := FullAt(rising, &reset, at("10:20")); got == nil || !got.Equal(at("11:00")) {
		t.Fatalf("rising: %v", got)
	}
	if got := FullAt(rising, nil, at("10:20")); got == nil {
		t.Fatal("no resetsAt: nil")
	}
	early := at("10:50")
	if got := FullAt(rising, &early, at("10:20")); got != nil {
		t.Fatalf("past resetsAt: %v", got)
	}
	flat := []sample{{At: at("10:00"), Used: 80}, {At: at("10:20"), Used: 80}}
	if got := FullAt(flat, &reset, at("10:20")); got != nil {
		t.Fatalf("flat: %v", got)
	}
	if got := FullAt(rising[:1], &reset, at("10:20")); got != nil {
		t.Fatalf("one sample: %v", got)
	}
	short := []sample{{At: at("10:00"), Used: 70}, {At: at("10:05"), Used: 80}}
	if got := FullAt(short, &reset, at("10:05")); got != nil {
		t.Fatalf("5 min of samples: %v", got)
	}
	if got := FullAt(rising, &reset, at("11:30")); got != nil {
		t.Fatalf("old samples: %v", got)
	}
	// 20% more at 10% in 20.5 min takes 41 min: 11:01:30, then the next minute.
	half := at("10:20").Add(30 * time.Second)
	odd := []sample{{At: at("10:00"), Used: 70}, {At: half, Used: 80}}
	if got := FullAt(odd, &reset, half); got == nil || !got.Equal(at("11:02")) {
		t.Fatalf("next minute: %v", got)
	}
}

// ReachAt gives the reserve time of a window: the use rises 0.5% each minute, so 90% is 20 min after the last sample.
func TestReachAtGivesTheReserveTime(t *testing.T) {
	at := func(hm string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", "2026-12-13 "+hm)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	rising := []sample{{At: at("10:00"), Used: 70}, {At: at("10:20"), Used: 80}}
	if got := ReachAt(rising, 90, nil, at("10:20")); got == nil || !got.Equal(at("10:40")) {
		t.Fatalf("90%%: %v", got)
	}
	// The reserve is reached already, and a flat use reaches nothing.
	if got := ReachAt(rising, 75, nil, at("10:20")); got != nil {
		t.Fatalf("75%%: %v", got)
	}
	if got := ReachAt([]sample{{At: at("10:00"), Used: 80}, {At: at("10:20"), Used: 80}}, 90, nil, at("10:20")); got != nil {
		t.Fatalf("flat: %v", got)
	}
}

func TestWindowAdd(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	r1, r2 := t0.Add(5*time.Hour), t0.Add(10*time.Hour)
	var w window
	w.add(sample{At: t0, Used: 10}, &r1)
	w.add(sample{At: t0.Add(30 * time.Second), Used: 11}, &r1)
	if len(w.Samples) != 1 {
		t.Fatalf("a sample within 1 min: %d samples", len(w.Samples))
	}
	jitter := r1.Add(2 * time.Second)
	w.add(sample{At: t0.Add(time.Minute), Used: 12}, &jitter)
	if len(w.Samples) != 2 {
		t.Fatalf("a resetsAt that moves by seconds: %d samples", len(w.Samples))
	}
	for i := range 100 {
		w.add(sample{At: t0.Add(time.Duration(i+2) * time.Minute), Used: 13}, &r1)
	}
	if len(w.Samples) != maxSamples {
		t.Fatalf("%d samples, want %d", len(w.Samples), maxSamples)
	}
	w.add(sample{At: t0.Add(5 * time.Hour), Used: 1}, &r2)
	if len(w.Samples) != 1 {
		t.Fatalf("a new resetsAt: %d samples", len(w.Samples))
	}
}
