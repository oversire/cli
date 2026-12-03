package finding

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{t: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)} }
func candidate(subject string) Candidate {
	return Candidate{Detector: "noTimeout", Repo: "acme/app", Subject: subject, Title: "T " + subject, Severity: wire.SeverityMedium,
		Evidence: wire.VerifyEvidence{Minutes: 10, Count: 1}, Minutes30d: 10, Fix: wire.FixWorkOrder}
}

func newStore(t *testing.T) (*Store, *clock) {
	t.Helper()
	c := newClock()
	st, err := OpenStore(filepath.Join(t.TempDir(), "findings.db"), c.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, c
}

func TestStoreDedupeKey(t *testing.T) {
	st, c := newStore(t)
	a, opened, err := st.Upsert(candidate("a.yml"))
	if err != nil || !opened || a.State != wire.FindingNew || a.ChangedBy != wire.ByDetector {
		t.Fatalf("first: %+v %v %v", a, opened, err)
	}
	c.add(time.Hour)
	next := candidate("a.yml")
	next.Minutes30d = 40
	b, opened, err := st.Upsert(next)
	if err != nil || opened || b.ID != a.ID || b.Minutes30d != 40 || !b.OpenedAt.Equal(a.OpenedAt) || !b.LastSeen.Equal(c.t) {
		t.Fatalf("again: %+v %v %v", b, opened, err)
	}
	if _, opened, _ = st.Upsert(candidate("b.yml")); !opened {
		t.Fatal("another subject must open another finding")
	}
	if want := FindingID("noTimeout", "acme/app", "a.yml"); a.ID != want || len(a.ID) != 3+16 {
		t.Fatalf("id %q", a.ID)
	}
}

func TestStoreResolveMarksFixed(t *testing.T) {
	st, c := newStore(t)
	st.Upsert(candidate("a.yml"))
	st.Upsert(candidate("b.yml"))
	c.add(time.Hour)
	fixed, err := st.Resolve("noTimeout", "acme/app", []string{"a.yml"}, c.t)
	if err != nil || len(fixed) != 1 || fixed[0].Subject != "b.yml" || fixed[0].State != wire.FindingFixed {
		t.Fatalf("got %+v %v", fixed, err)
	}
	act, _ := st.Active("noTimeout", "acme/app")
	if len(act) != 1 || act[0].Subject != "a.yml" {
		t.Fatalf("active %+v", act)
	}
	if repos, _ := st.ActiveRepos("noTimeout"); len(repos) != 1 || repos[0] != "acme/app" {
		t.Fatalf("repos %v", repos)
	}
	if n := st.ActiveCount("Acme/App"); n != 1 {
		t.Fatalf("active count %d", n)
	}
}

func TestStoreReopensFixedWhenWasteReturns(t *testing.T) {
	st, c := newStore(t)
	st.Upsert(candidate("a.yml"))
	st.Resolve("noTimeout", "acme/app", nil, c.t)
	c.add(time.Hour)
	f, opened, err := st.Upsert(candidate("a.yml"))
	if err != nil || opened || f.State != wire.FindingOpen || f.ChangedBy != wire.ByDetector {
		t.Fatalf("got %+v %v %v", f, opened, err)
	}
}

func TestStoreIgnoredUntilThenOpen(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	until := c.t.Add(24 * time.Hour)
	if _, err := st.SetState(f.ID, wire.VerifyFindingPatch{State: wire.FindingIgnored, Reason: "known", Until: &until}, string(wire.ByHuman)); err != nil {
		t.Fatal(err)
	}
	c.add(time.Hour)
	if g, _, _ := st.Upsert(candidate("a.yml")); g.State != wire.FindingIgnored {
		t.Fatalf("state %s", g.State)
	}
	c.add(24 * time.Hour)
	g, _, _ := st.Upsert(candidate("a.yml"))
	if g.State != wire.FindingOpen || g.Reason != "" || g.Until != nil {
		t.Fatalf("got %+v", g)
	}
}

func TestStoreIgnoredAlwaysStays(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	st.SetState(f.ID, wire.VerifyFindingPatch{State: wire.FindingIgnored, Reason: "never"}, string(wire.ByHuman))
	c.add(400 * 24 * time.Hour)
	if g, _, _ := st.Upsert(candidate("a.yml")); g.State != wire.FindingIgnored {
		t.Fatalf("state %s", g.State)
	}
	if fixed, _ := st.Resolve("noTimeout", "acme/app", nil, c.t); len(fixed) != 0 {
		t.Fatalf("an ignored finding must not resolve: %+v", fixed)
	}
}

func TestStoreSetStateRejectsFixedFromUser(t *testing.T) {
	st, _ := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	for _, by := range []string{"human", "agent"} {
		if _, err := st.SetState(f.ID, wire.VerifyFindingPatch{State: wire.FindingFixed}, by); !errors.Is(err, ErrBadState) {
			t.Fatalf("%s: %v", by, err)
		}
	}
	if _, err := st.SetState(f.ID, wire.VerifyFindingPatch{State: "weird"}, "human"); !errors.Is(err, ErrBadState) {
		t.Fatal(err)
	}
	if _, err := st.SetState("vf_none", wire.VerifyFindingPatch{State: wire.FindingOpen}, "human"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	g, err := st.SetState(f.ID, wire.VerifyFindingPatch{State: wire.FindingInProgress, Item: "OVERSIRE-9", Run: "run1"}, "agent")
	if err != nil || g.State != wire.FindingInProgress || g.Item != "OVERSIRE-9" || g.Run != "run1" || g.ChangedBy != wire.ByAgent {
		t.Fatalf("got %+v %v", g, err)
	}
}

func TestStoreIgnoreNeedsReason(t *testing.T) {
	st, _ := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	if _, err := st.SetState(f.ID, wire.VerifyFindingPatch{State: wire.FindingIgnored, Reason: "  "}, "human"); !errors.Is(err, ErrBadState) {
		t.Fatal(err)
	}
}

func TestStoreListOrderCountsAndPaging(t *testing.T) {
	st, _ := newStore(t)
	low, high := candidate("low"), candidate("high")
	low.Severity, high.Severity = wire.SeverityLow, wire.SeverityHigh
	other := candidate("x")
	other.Repo = "beta/lib"
	for _, c := range []Candidate{low, high, other, candidate("m")} {
		st.Upsert(c)
	}
	f, _, _ := st.Upsert(candidate("m"))
	st.SetState(f.ID, wire.VerifyFindingPatch{State: wire.FindingInProgress}, "human")
	page, err := st.List(Query{Limit: 2})
	if err != nil || len(page.Findings) != 2 || page.Findings[0].Subject != "high" || page.Next != "2" {
		t.Fatalf("got %+v %v", page, err)
	}
	if page.Counts[wire.FindingNew] != 3 || page.Counts[wire.FindingInProgress] != 1 {
		t.Fatalf("counts %v", page.Counts)
	}
	rest, _ := st.List(Query{Limit: 2, After: page.Next})
	if len(rest.Findings) != 2 || rest.Next != "" {
		t.Fatalf("rest %+v", rest)
	}
	prog, _ := st.List(Query{States: []wire.VerifyFindingState{wire.FindingInProgress}})
	if len(prog.Findings) != 1 || prog.Counts[wire.FindingNew] != 3 {
		t.Fatalf("state filter %+v", prog)
	}
	org, _ := st.List(Query{Orgs: []string{"beta"}})
	if len(org.Findings) != 1 || org.Findings[0].Repo != "beta/lib" {
		t.Fatalf("org filter %+v", org)
	}
}

func TestStorePruneDropsOldFixed(t *testing.T) {
	st, c := newStore(t)
	st.Upsert(candidate("a.yml"))
	st.Resolve("noTimeout", "acme/app", nil, c.t)
	c.add(89 * 24 * time.Hour)
	st.Prune(c.t)
	if p, _ := st.List(Query{}); len(p.Findings) != 1 {
		t.Fatal("pruned too early")
	}
	c.add(2 * 24 * time.Hour)
	st.Prune(c.t)
	if p, _ := st.List(Query{}); len(p.Findings) != 0 {
		t.Fatal("not pruned")
	}
}

func TestStoreLastRun(t *testing.T) {
	st, c := newStore(t)
	if st.LastRun() != nil {
		t.Fatal("want nil")
	}
	st.SetLastRun(c.t)
	if got := st.LastRun(); got == nil || !got.Equal(c.t) {
		t.Fatalf("got %v", got)
	}
}
