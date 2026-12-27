package finding

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/store"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{t: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)} }
func candidate(subject string) Candidate {
	return Candidate{Detector: "noTimeout", Repo: "acme/app", Subject: subject, Title: "T " + subject, Severity: checks.SeverityMedium,
		Evidence: checks.VerifyEvidence{Minutes: 10, Count: 1}, Minutes30d: 10, Fix: checks.FixWorkOrder}
}

func newStore(t *testing.T) (*Store, *clock) {
	t.Helper()
	c := newClock()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := MoveState(t.Context(), t.TempDir(), db); err != nil {
		t.Fatal(err)
	}
	return NewStore(db, c.now), c
}

// must fails the test on the error of a setup step.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func seed(t *testing.T, st *Store, c Candidate) {
	t.Helper()
	_, _, err := st.Upsert(c)
	must(t, err)
}

func setState(t *testing.T, st *Store, id string, patch checks.VerifyFindingPatch, by string) {
	t.Helper()
	_, err := st.SetState(id, patch, by)
	must(t, err)
}

func putAI(t *testing.T, st *Store, in checks.VerifyFindingsAI) {
	t.Helper()
	_, _, err := st.PutAI(in)
	must(t, err)
}

func TestStoreDedupeKey(t *testing.T) {
	st, c := newStore(t)
	a, opened, err := st.Upsert(candidate("a.yml"))
	if err != nil || !opened || a.State != checks.FindingNew || a.ChangedBy != checks.ByDetector {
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
	seed(t, st, candidate("a.yml"))
	seed(t, st, candidate("b.yml"))
	c.add(time.Hour)
	fixed, err := st.Resolve("noTimeout", "acme/app", []string{"a.yml"}, c.t)
	if err != nil || len(fixed) != 1 || fixed[0].Subject != "b.yml" || fixed[0].State != checks.FindingFixed {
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
	seed(t, st, candidate("a.yml"))
	if _, err := st.Resolve("noTimeout", "acme/app", nil, c.t); err != nil {
		t.Fatal(err)
	}
	c.add(time.Hour)
	f, opened, err := st.Upsert(candidate("a.yml"))
	if err != nil || opened || f.State != checks.FindingOpen || f.ChangedBy != checks.ByDetector {
		t.Fatalf("got %+v %v %v", f, opened, err)
	}
}

func TestStoreIgnoredUntilThenOpen(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	until := c.t.Add(24 * time.Hour)
	if _, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: checks.FindingIgnored, Reason: "known", Until: &until}, string(checks.ByHuman)); err != nil {
		t.Fatal(err)
	}
	c.add(time.Hour)
	if g, _, _ := st.Upsert(candidate("a.yml")); g.State != checks.FindingIgnored {
		t.Fatalf("state %s", g.State)
	}
	c.add(24 * time.Hour)
	g, _, _ := st.Upsert(candidate("a.yml"))
	if g.State != checks.FindingOpen || g.Reason != "" || g.Until != nil {
		t.Fatalf("got %+v", g)
	}
}

func TestStoreIgnoredAlwaysStays(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	setState(t, st, f.ID, checks.VerifyFindingPatch{State: checks.FindingIgnored, Reason: "never"}, string(checks.ByHuman))
	c.add(400 * 24 * time.Hour)
	if g, _, _ := st.Upsert(candidate("a.yml")); g.State != checks.FindingIgnored {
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
		if _, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: checks.FindingFixed}, by); !errors.Is(err, ErrBadState) {
			t.Fatalf("%s: %v", by, err)
		}
	}
	if _, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: "weird"}, "human"); !errors.Is(err, ErrBadState) {
		t.Fatal(err)
	}
	if _, err := st.SetState("vf_none", checks.VerifyFindingPatch{State: checks.FindingOpen}, "human"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	g, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: checks.FindingInProgress, Item: "OVERSIRE-9", Run: "run1"}, "agent")
	if err != nil || g.State != checks.FindingInProgress || g.Item != "OVERSIRE-9" || g.Run != "run1" || g.ChangedBy != checks.ByAgent {
		t.Fatalf("got %+v %v", g, err)
	}
}

func TestStoreIgnoreNeedsReason(t *testing.T) {
	st, _ := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	if _, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: checks.FindingIgnored, Reason: "  "}, "human"); !errors.Is(err, ErrBadState) {
		t.Fatal(err)
	}
}

func TestStoreListOrderCountsAndPaging(t *testing.T) {
	st, _ := newStore(t)
	low, high := candidate("low"), candidate("high")
	low.Severity, high.Severity = checks.SeverityLow, checks.SeverityHigh
	other := candidate("x")
	other.Repo = "beta/lib"
	for _, c := range []Candidate{low, high, other, candidate("m")} {
		seed(t, st, c)
	}
	f, _, _ := st.Upsert(candidate("m"))
	setState(t, st, f.ID, checks.VerifyFindingPatch{State: checks.FindingInProgress, Item: "OVERSIRE-1"}, "human")
	page, err := st.List(Query{Limit: 2})
	if err != nil || len(page.Findings) != 2 || page.Findings[0].Subject != "high" || page.Next != "2" {
		t.Fatalf("got %+v %v", page, err)
	}
	if page.Counts[checks.FindingNew] != 3 || page.Counts[checks.FindingInProgress] != 1 {
		t.Fatalf("counts %v", page.Counts)
	}
	rest, _ := st.List(Query{Limit: 2, After: page.Next})
	if len(rest.Findings) != 2 || rest.Next != "" {
		t.Fatalf("rest %+v", rest)
	}
	prog, _ := st.List(Query{States: []checks.VerifyFindingState{checks.FindingInProgress}})
	if len(prog.Findings) != 1 || prog.Counts[checks.FindingNew] != 3 {
		t.Fatalf("state filter %+v", prog)
	}
	org, _ := st.List(Query{Orgs: []string{"beta"}})
	if len(org.Findings) != 1 || org.Findings[0].Repo != "beta/lib" {
		t.Fatalf("org filter %+v", org)
	}
}

func TestStorePruneDropsOldFixed(t *testing.T) {
	st, c := newStore(t)
	seed(t, st, candidate("a.yml"))
	if _, err := st.Resolve("noTimeout", "acme/app", nil, c.t); err != nil {
		t.Fatal(err)
	}
	c.add(89 * 24 * time.Hour)
	must(t, st.Prune(c.t))
	if p, _ := st.List(Query{}); len(p.Findings) != 1 {
		t.Fatal("pruned too early")
	}
	c.add(2 * 24 * time.Hour)
	must(t, st.Prune(c.t))
	if p, _ := st.List(Query{}); len(p.Findings) != 0 {
		t.Fatal("not pruned")
	}
}

func TestStoreLastRun(t *testing.T) {
	st, c := newStore(t)
	if st.LastRun() != nil {
		t.Fatal("want nil")
	}
	must(t, st.SetLastRun(c.t))
	if got := st.LastRun(); got == nil || !got.Equal(c.t) {
		t.Fatalf("got %v", got)
	}
}

func aiWrite(c *clock, findings ...checks.VerifyFindingAI) checks.VerifyFindingsAI {
	return checks.VerifyFindingsAI{Week: "2026-W23", At: c.t, Model: "m1", Findings: findings}
}

func TestStorePutAIKeepsState(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	n, changed, err := st.PutAI(aiWrite(c, checks.VerifyFindingAI{ID: f.ID, Rank: 1, Why: "No timeout.", Fix: checks.FixItem,
		FixShape: checks.FixShapeTimeout, Diff: "+ timeout-minutes: 30", Steps: []string{"Add a timeout."}}))
	if err != nil || n != 1 || len(changed) != 1 {
		t.Fatalf("got %d %+v %v", n, changed, err)
	}
	g, _, _ := st.Get(f.ID)
	if g.State != checks.FindingNew || g.Rank != 1 || g.Why != "No timeout." || g.Fix != checks.FixItem || g.FixShape != checks.FixShapeTimeout ||
		g.Diff == "" || len(g.Steps) != 1 || g.AIAt == nil || !g.AIAt.Equal(c.t) || g.AIModel != "m1" || g.ChangedAt != nil {
		t.Fatalf("got %+v", g)
	}
}

func TestStorePutAISkipsUnknownID(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	n, changed, err := st.PutAI(aiWrite(c, checks.VerifyFindingAI{ID: "vf_none", Rank: 1, Why: "x", Fix: checks.FixItem},
		checks.VerifyFindingAI{ID: f.ID, Rank: 2, Why: "y", Fix: checks.FixItem}))
	if err != nil || n != 1 || len(changed) != 1 || changed[0].ID != f.ID {
		t.Fatalf("got %d %+v %v", n, changed, err)
	}
	if _, ok, _ := st.Get("vf_none"); ok {
		t.Fatal("an unknown id made a finding")
	}
}

func TestStorePutAIRejectsBadFix(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	good := checks.VerifyFindingAI{ID: f.ID, Rank: 1, Why: "x", Fix: checks.FixItem}
	bad := map[string]func(*checks.VerifyFindingsAI){
		"fix":   func(in *checks.VerifyFindingsAI) { in.Findings[1].Fix = "patch" },
		"shape": func(in *checks.VerifyFindingsAI) { in.Findings[1].FixShape = "magic" },
		"rank":  func(in *checks.VerifyFindingsAI) { in.Findings[1].Rank = 0 },
		"id":    func(in *checks.VerifyFindingsAI) { in.Findings[1].ID = "" },
		"week":  func(in *checks.VerifyFindingsAI) { in.Week = "2026-50" },
		"note":  func(in *checks.VerifyFindingsAI) { in.Note = &checks.VerifyFindingsNote{Text: " "} },
	}
	for name, change := range bad {
		in := aiWrite(c, good, good)
		change(&in)
		if _, _, err := st.PutAI(in); !errors.Is(err, ErrBadAI) || err.Error() == ErrBadAI.Error() {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if g, _, _ := st.Get(f.ID); g.AIAt != nil {
		t.Fatal("a refused write changed the finding")
	}
}

func TestStorePutAIDropsOldRanks(t *testing.T) {
	st, c := newStore(t)
	a, _, _ := st.Upsert(candidate("a.yml"))
	b, _, _ := st.Upsert(candidate("b.yml"))
	putAI(t, st, aiWrite(c, checks.VerifyFindingAI{ID: a.ID, Rank: 1, Why: "a", Fix: checks.FixItem}, checks.VerifyFindingAI{ID: b.ID, Rank: 2, Why: "b", Fix: checks.FixItem}))
	c.add(7 * 24 * time.Hour)
	n, changed, err := st.PutAI(aiWrite(c, checks.VerifyFindingAI{ID: b.ID, Rank: 1, Why: "b2", Fix: checks.FixItem}))
	if err != nil || n != 1 || len(changed) != 2 {
		t.Fatalf("got %d %+v %v", n, changed, err)
	}
	if g, _, _ := st.Get(a.ID); g.Rank != 0 || g.Why != "a" {
		t.Fatalf("a %+v", g)
	}
	// An empty list keeps the ranks.
	if _, changed, _ := st.PutAI(aiWrite(c)); len(changed) != 0 {
		t.Fatalf("empty: %+v", changed)
	}
	if g, _, _ := st.Get(b.ID); g.Rank != 1 {
		t.Fatalf("b %+v", g)
	}
}

func TestStoreNoteNewest(t *testing.T) {
	st, c := newStore(t)
	if _, ok, err := st.Note(); ok || err != nil {
		t.Fatalf("empty: %v %v", ok, err)
	}
	since := c.t.Add(-7 * 24 * time.Hour)
	in := aiWrite(c)
	in.Note = &checks.VerifyFindingsNote{Text: "old", Period: checks.VerifyNotePeriod{Since: since, Until: c.t}}
	putAI(t, st, in)
	in.Note.Text = "first"
	putAI(t, st, in)
	c.add(7 * 24 * time.Hour)
	in = aiWrite(c)
	in.Week = "2026-W24"
	in.Note = &checks.VerifyFindingsNote{Text: "second", Period: checks.VerifyNotePeriod{Since: since, Until: c.t}}
	putAI(t, st, in)
	// A write without a note keeps the note.
	putAI(t, st, aiWrite(c))
	n, ok, err := st.Note()
	if err != nil || !ok || n.Week != "2026-W24" || n.Text != "second" || !n.At.Equal(c.t) || n.Model != "m1" || n.Since == nil || !n.Since.Equal(since) ||
		n.Until == nil || !n.Until.Equal(c.t) {
		t.Fatalf("got %+v %v %v", n, ok, err)
	}
	var weeks int
	must(t, st.db.Read(t.Context()).QueryRowContext(t.Context(), "SELECT COUNT(*) FROM finding_notes").Scan(&weeks))
	if weeks != 2 {
		t.Fatalf("%d notes", weeks)
	}
}

func TestStoreUpsertKeepsAIFields(t *testing.T) {
	st, c := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	putAI(t, st, aiWrite(c, checks.VerifyFindingAI{ID: f.ID, Rank: 1, Why: "w", Fix: checks.FixMapChange, Steps: []string{"s"}}))
	c.add(time.Hour)
	g, _, err := st.Upsert(candidate("a.yml"))
	if err != nil || g.Fix != checks.FixMapChange || g.Rank != 1 || g.Why != "w" || len(g.Steps) != 1 || g.AIAt == nil {
		t.Fatalf("got %+v %v", g, err)
	}
}

func TestSetStateInProgressNeedsLinks(t *testing.T) {
	st, _ := newStore(t)
	f, _, _ := st.Upsert(candidate("a.yml"))
	if _, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: checks.FindingInProgress, Run: "rb_1"}, "human"); !errors.Is(err, ErrBadState) {
		t.Fatalf("no links: %v", err)
	}
	g, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: checks.FindingInProgress, Session: "s_1", PR: "https://x/pull/1"}, "agent")
	if err != nil || g.Session != "s_1" || g.PR != "https://x/pull/1" {
		t.Fatalf("session: %+v %v", g, err)
	}
	setState(t, st, f.ID, checks.VerifyFindingPatch{State: checks.FindingOpen}, "human")
	// The session on the finding is enough.
	if _, err := st.SetState(f.ID, checks.VerifyFindingPatch{State: checks.FindingInProgress}, "human"); err != nil {
		t.Fatal(err)
	}
}

type runEnds map[string]time.Time

func (e runEnds) RunEnd(id string) (time.Time, bool) { t, ok := e[id]; return t, ok }

func TestInProgressWithoutRunEndOpensAfter14Days(t *testing.T) {
	st, c := newStore(t)
	st.RunEnds = runEnds{}
	f, _, _ := st.Upsert(candidate("a.yml"))
	// The run is not known here: it ran on another machine.
	setState(t, st, f.ID, checks.VerifyFindingPatch{State: checks.FindingInProgress, Item: "OVERSIRE-1", Run: "rb_far"}, "human")
	c.add(14*24*time.Hour - time.Hour)
	if g, _, reason, _ := st.upsert(candidate("a.yml")); g.State != checks.FindingInProgress || reason != "" {
		t.Fatalf("13 days: %s %q", g.State, reason)
	}
	c.add(time.Hour)
	g, _, reason, err := st.upsert(candidate("a.yml"))
	if err != nil || g.State != checks.FindingOpen || g.ChangedBy != checks.ByDetector || !g.ChangedAt.Equal(c.t) || reason != "The fix did not end in 14 days." || g.Item != "OVERSIRE-1" {
		t.Fatalf("14 days: %+v %q %v", g, reason, err)
	}
}
