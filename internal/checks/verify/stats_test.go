package verify

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// statsRun adds a run that started after wait and ran for dur, with one answer for each kind in kinds.
func statsRun(t *testing.T, l *Ledger, now *time.Time, id, repo string, queued time.Time, wait, dur time.Duration, kinds ...checks.VerifyAnswer) {
	t.Helper()
	ctx := context.Background()
	r := run(id, "k"+id, checks.VerifyPassed, queued)
	r.Repo = repo
	start, end := queued.Add(wait), queued.Add(wait+dur)
	r.StartedAt, r.EndedAt, r.DurationMs = &start, &end, dur.Milliseconds()
	if err := l.Add(ctx, r); err != nil {
		t.Fatal(err)
	}
	*now = queued
	for _, k := range kinds {
		if err := l.Answer(ctx, id, k, "mbp"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLedgerStatsCountsAndPrevious(t *testing.T) {
	l, now := testLedger(t)
	at := t0.Add(-time.Hour) // Dec 3, 09:00 UTC
	statsRun(t, l, now, "a", "o/r", at, 10*time.Second, 40*time.Second, checks.VerifyRan, checks.VerifyShared, checks.VerifyCached)
	statsRun(t, l, now, "b", "o/r", at.Add(5*time.Second), 6*time.Minute, 20*time.Second, checks.VerifyRan)
	statsRun(t, l, now, "c", "x/y", at, 0, time.Minute, checks.VerifyRan)
	statsRun(t, l, now, "d", "o/r", at.Add(-8*statsDay), 0, time.Minute, checks.VerifyRan, checks.VerifyCached)
	s, err := l.Stats(context.Background(), StatsQuery{Days: 7, Org: "o", Now: t0, Loc: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if s.Requests != 4 || s.Ran != 2 || s.Shared != 1 || s.Cached != 1 || s.SavedSeconds != 80 {
		t.Fatalf("counts %+v", s.VerifyCounts)
	}
	if s.Previous.Requests != 2 || s.Previous.Cached != 1 {
		t.Fatalf("previous %+v", s.Previous)
	}
	if s.ByHour[9] != 5 || len(s.ByHour) != 24 {
		t.Fatalf("hours count all orgs: %v", s.ByHour)
	}
	if len(s.Repos) != 1 || s.Repos[0].Repo != "o/r" || s.Repos[0].Requests != 4 || s.Repos[0].CachedRate != 0.25 || s.Repos[0].MedianSeconds != 30 {
		t.Fatalf("repos %+v", s.Repos)
	}
	if s.Waits.Over5Min != 1 || s.Waits.PeakQueue != 2 || s.Waits.MedianSeconds != 10 {
		t.Fatalf("waits %+v", s.Waits)
	}
}

func TestStatsRouteDaysAndSlots(t *testing.T) {
	r := newRig(t, nil)
	if w := r.serve(t, member, "GET", "/v1/verify/stats?days=14", ""); w.Code != 400 {
		t.Fatalf("days=14 %d", w.Code)
	}
	w := r.serve(t, member, "GET", "/v1/verify/stats?days=30", "")
	var s checks.VerifyStats
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if s.Days != 30 || len(s.Slots) != 1 || s.Slots[0].Machine != "mbp" || s.Slots[0].Total != 2 || len(s.ByHour) != 24 || s.Repos == nil {
		t.Fatalf("%+v", s)
	}
}
