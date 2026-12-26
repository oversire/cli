package review

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code/review/reviewtest"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeRows gives fixed git.merge rows.
type fakeRows struct{ rows []wire.Event }

func (f fakeRows) Query(_ context.Context, q wire.EventQuery) (wire.EventPage, error) {
	page := wire.EventPage{Events: []wire.Event{}}
	for _, ev := range f.rows {
		if ev.Item == q.Item {
			page.Events = append(page.Events, ev)
		}
	}
	return page, nil
}

func (f fakeRows) QueryAll(context.Context, wire.EventQuery) (wire.EventPage, error) {
	return wire.EventPage{Events: append([]wire.Event{}, f.rows...)}, nil
}

// mergeRow makes the git.merge row of a merge. A nil payload is a row that retention cleared.
func mergeRow(item, sha, base, summary, machine string, payload map[string]any) wire.Event {
	ev := wire.Event{Seq: 1}
	ev.ID, ev.Kind, ev.Item, ev.Machine, ev.Summary = "git:"+sha+":refs/heads/"+base, wire.KindGitMerge, item, machine, summary
	ev.At = time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	if payload != nil {
		ev.Payload, _ = json.Marshal(payload)
	}
	return ev
}

// forget clears the landed range of the record of key, as a record from an older daemon has it.
func (c landedCase) forget(key string) {
	c.r.Engine.mu.Lock()
	defer c.r.Engine.mu.Unlock()
	rec := c.r.Engine.recs[id(wire.ReviewCode, key)]
	rec.Landed, rec.Backfilled = nil, false
}

func (c landedCase) rows(rows ...wire.Event) { c.r.Engine.d.MergeRows = fakeRows{rows} }

func (c landedCase) refExists() bool {
	return exec.Command("git", "-C", c.app, "rev-parse", "--verify", "--quiet", "refs/oversire/landed/app-1/app").Run() == nil
}

func (c landedCase) expire() {
	c.w.Git(c.app, "reflog", "expire", "--expire=now", "--all")
}

func TestBackfillReflogExact(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.forget("APP-1")
	c.w.Git(c.app, "update-ref", "-d", "refs/oversire/landed/app-1/app")
	c.rows(mergeRow("APP-1", c.new, "main", "Merged app-1 into main (app)", "mbp", map[string]any{"commits": 2, "worktree": c.app, "mode": "fastForward"}))
	res, err := c.r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || res.Checked != 1 || len(res.Rows) != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	row := res.Rows[0]
	if row.Source != wire.LandedReflog || row.From != c.old || row.To != c.new || row.Commits != 2 || row.Repo != "app" {
		t.Fatalf("%+v", row)
	}
	rec := c.r.rec_("APP-1")
	if !rec.Backfilled || len(rec.Landed) != 1 || rec.Landed[0].From != c.old || rec.Landed[0].Ref == "" || !c.refExists() {
		t.Fatalf("%+v", rec)
	}
	// A second run changes nothing.
	again, err := c.r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || again.Checked != 0 || again.Skipped != 1 || len(again.Rows) != 0 {
		t.Fatalf("%v %+v", err, again)
	}
}

func TestBackfillPrunedPayload(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.forget("APP-1")
	c.rows(mergeRow("APP-1", c.new, "main", "Merged app-1 into main (app)", "mbp", nil))
	res, err := c.r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || len(res.Rows) != 1 || res.Rows[0].Source != wire.LandedReflog || res.Rows[0].From != c.old || res.Rows[0].Commits != 2 {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestBackfillCountEstimate(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.forget("APP-1")
	c.expire()
	c.rows(mergeRow("APP-1", c.new, "main", "Merged app-1 into main (app)", "mbp", map[string]any{"commits": 2, "worktree": c.app}))
	res, err := c.r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || len(res.Rows) != 1 || res.Rows[0].Source != wire.LandedCount || res.Rows[0].From != c.old {
		t.Fatalf("%v %+v", err, res)
	}
	if l := c.r.rec_("APP-1").Landed[0]; l.Source != wire.LandedCount || !c.refExists() {
		t.Fatalf("%+v", l)
	}
}

func TestBackfillCountRefusesMergeCommit(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	w.Commit(app, "b1", map[string]string{"b.go": "package lib\n"})
	w.Git(app, "checkout", "-q", "-b", "app-1")
	w.Commit(app, "f1", map[string]string{"f1.go": "package lib\n"})
	w.Commit(app, "f2", map[string]string{"f2.go": "package lib\n"})
	w.Git(app, "checkout", "-q", "main")
	w.Git(app, "merge", "-q", "--no-ff", "-m", "Merge app-1", "app-1")
	merge := w.Git(app, "rev-parse", "HEAD")
	w.Git(app, "reflog", "expire", "--expire=now", "--all")
	r := newRig(t, w.Root)
	r.Engine.d.MergeRows = fakeRows{[]wire.Event{mergeRow("APP-1", merge, "main", "Merged app-1 into main (app)", "mbp", map[string]any{"commits": 2, "worktree": app})}}
	setMerged(r, "APP-1", w.Root)
	res, err := r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || len(res.Rows) != 1 || res.Rows[0].Source != wire.LandedNone || !strings.Contains(res.Rows[0].Reason, "does not match") {
		t.Fatalf("%v %+v", err, res)
	}
	l := r.rec_("APP-1").Landed[0]
	if l.From != "" || l.Ref != "" || l.To != merge {
		t.Fatalf("%+v", l)
	}
	// An entry with no range gives no diff.
	if _, err := r.Diff(context.Background(), "APP-1", "app", "f1.go", false); err == nil {
		t.Fatal("a diff with no range")
	}
}

// setMerged makes a merged code record of key with no landed range.
func setMerged(r *rig, key, root string) {
	r.Engine.mu.Lock()
	defer r.Engine.mu.Unlock()
	rec := r.Engine.rec(wire.ReviewCode, key)
	at := r.Clock.Now()
	rec.MergedAt, rec.Root = &at, root
}

func TestBackfillNoEventRow(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.forget("APP-1")
	res, err := c.r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || len(res.Rows) != 1 || res.Rows[0].Source != wire.LandedReflog || res.Rows[0].From != c.old || res.Rows[0].To != c.new {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestBackfillSkipsOtherRows(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	sha := w.Commit(app, "More", map[string]string{"m.go": "package lib\n"})
	r := newRig(t, w.Root)
	setMerged(r, "APP-1", w.Root)
	r.Engine.d.MergeRows = fakeRows{[]wire.Event{
		mergeRow("APP-1", sha, "feature", "Merged main into feature", "mbp", map[string]any{"branch": "main"}),
		mergeRow("APP-1", sha, "main", "Merged app-1 into main (app)", "mba", map[string]any{"worktree": app}),
		mergeRow("APP-3", sha, "main", "Merged pull into main", "mbp", map[string]any{"branch": "pull"}),
	}}
	res, err := r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || len(res.Rows) != 1 || res.Rows[0].Source != wire.LandedNone || res.Rows[0].Repo != "" {
		t.Fatalf("%v %+v", err, res)
	}
	if rec := r.rec_("APP-1"); len(rec.Landed) != 0 || !rec.Backfilled {
		t.Fatalf("%+v", rec)
	}
	r.Engine.mu.Lock()
	defer r.Engine.mu.Unlock()
	if r.Engine.recs[id(wire.ReviewCode, "APP-3")] != nil {
		t.Fatal("a record for a pull")
	}
}

func TestBackfillRecordForRowWithNoReview(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	// The review record is gone, and only the row stays. The branch of the row is a prefix match of the key.
	c.r.Engine.mu.Lock()
	delete(c.r.Engine.recs, id(wire.ReviewCode, "APP-1"))
	c.r.Engine.mu.Unlock()
	c.w.Git(c.app, "update-ref", "-d", "refs/oversire/landed/app-1/app")
	c.rows(mergeRow("APP-1", c.new, "main", "Merged app-1/fix-it into main", "mbp", nil))
	dry, err := c.r.Backfill(context.Background(), wire.BackfillRequest{DryRun: true})
	if err != nil || len(dry.Rows) != 1 || dry.Checked != 1 {
		t.Fatalf("%v %+v", err, dry)
	}
	if len(c.r.Merged(context.Background())) != 0 || c.refExists() {
		t.Fatal("a dry run wrote")
	}
	if _, err := c.r.Backfill(context.Background(), wire.BackfillRequest{}); err != nil {
		t.Fatal(err)
	}
	m := c.r.Merged(context.Background())
	if len(m) != 1 || m[0].Key != "APP-1" || m[0].Root != c.w.Root || len(m[0].Landed) != 1 || m[0].Landed[0].Source != wire.LandedReflog ||
		m[0].MergedAt == nil || !m[0].MergedAt.Equal(time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", m)
	}
	// The record is on disk.
	if recs, err := NewStore(c.r.Store).load(); err != nil || len(recs) != 1 || recs[0].Key != "APP-1" {
		t.Fatal(err, recs)
	}
}

func TestBackfillPRModeMarksDone(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	r := newRig(t, w.Root)
	setMerged(r, "APP-1", w.Root)
	r.Engine.mu.Lock()
	r.Engine.recs[id(wire.ReviewCode, "APP-1")].Mode = wire.ReviewModePR
	r.Engine.mu.Unlock()
	res, err := r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || res.Skipped != 1 || res.Checked != 0 || len(res.Rows) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if rec := r.rec_("APP-1"); !rec.Backfilled || len(rec.Landed) != 0 {
		t.Fatalf("%+v", rec)
	}
}

func TestBackfillDryRunWritesNothing(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.forget("APP-1")
	c.w.Git(c.app, "update-ref", "-d", "refs/oversire/landed/app-1/app")
	res, err := c.r.Backfill(context.Background(), wire.BackfillRequest{DryRun: true})
	if err != nil || len(res.Rows) != 1 || res.Rows[0].Source != wire.LandedReflog {
		t.Fatalf("%v %+v", err, res)
	}
	if rec := c.r.rec_("APP-1"); rec.Backfilled || len(rec.Landed) != 0 || c.refExists() {
		t.Fatalf("%+v", rec)
	}
}

func TestBackfillKey(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	ctx := context.Background()
	// A key checks a record again, even when it is done.
	res, err := c.r.Backfill(ctx, wire.BackfillRequest{Key: "app-1"})
	if err != nil || res.Checked != 1 || len(res.Rows) != 1 || res.Rows[0].Source != wire.LandedReflog {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err := c.r.Backfill(ctx, wire.BackfillRequest{Key: "NOPE-1"}); !kindIs(err, server.NotFound) {
		t.Errorf("unknown key: %v", err)
	}
	if _, err := c.r.Backfill(ctx, wire.BackfillRequest{Key: "bad key"}); !kindIs(err, server.Invalid) {
		t.Errorf("bad key: %v", err)
	}
}

func TestBackfillRoute(t *testing.T) {
	t.Parallel()
	c := mergeApp(t, true, false)
	c.forget("APP-1")
	loop, tailnet := serve(t, c.r.Engine)
	code, body := send(t, "POST", loop+"/v1/reviews/backfill", `{"dryRun":true}`)
	res := decodeAs[wire.BackfillResult](t, body)
	if code != 200 || len(res.Rows) != 1 || res.Checked != 1 {
		t.Fatal(code, body)
	}
	if code, _ := send(t, "POST", tailnet+"/v1/reviews/backfill", `{}`, "Authorization", "Bearer good"); code != 404 && code != 405 {
		t.Fatalf("the route is on the tailnet: %d", code)
	}
}

func TestParseMergeRow(t *testing.T) {
	t.Parallel()
	ev := func(id, summary string, payload map[string]any) wire.Event {
		e := mergeRow("OVERSIRE-673", "x", "main", summary, "mbp", payload)
		e.ID = id
		return e
	}
	cases := []struct {
		name string
		ev   wire.Event
		want [4]string
		ok   bool
	}{
		{"review row", ev("git:abc123:refs/heads/main", "Merged oversire-673/keep-it into main (cli)", nil), [4]string{"abc123", "main", "cli", "oversire-673/keep-it"}, true},
		{"id suffix", ev("git:abc123:refs/heads/dev:merge", "Merged oversire-673 into dev (fast-forward, 5 commits)", nil), [4]string{"abc123", "dev", "", "oversire-673"}, true},
		{"slash base", ev("git:abc123:refs/heads/rel/1.0", "Merged me/oversire-673 into rel/1.0", map[string]any{"worktree": "/w/app"}), [4]string{"abc123", "rel/1.0", "app", "me/oversire-673"}, true},
		{"payload only", ev("git:abc123:refs/heads/main", "", map[string]any{"branch": "oversire-673/x", "worktree": "/w/app"}), [4]string{"abc123", "main", "app", "oversire-673/x"}, true},
		{"other branch", ev("git:abc123:refs/heads/main", "Merged oversire-6730/x into main", nil), [4]string{}, false},
		{"pull", ev("git:abc123:refs/heads/main", "Merged pull into main", nil), [4]string{}, false},
		{"no ref", ev("git:abc123", "Merged oversire-673 into main", nil), [4]string{}, false},
	}
	for _, c := range cases {
		sha, base, repo, branch, ok := parseMergeRow(c.ev, "OVERSIRE-673")
		if ok != c.ok || ok && [4]string{sha, base, repo, branch} != c.want {
			t.Errorf("%s: %v %q %q %q %q", c.name, ok, sha, base, repo, branch)
		}
	}
	other := ev("git:abc123:refs/heads/main", "Merged oversire-673 into main", nil)
	other.Kind = wire.KindGitPush
	if _, _, _, _, ok := parseMergeRow(other, "OVERSIRE-673"); ok {
		t.Error("a push row")
	}
}

// oldRecord makes APP-1 a review that merged outside OverSire: a record with no merge time and a merge row.
func oldRecord(t *testing.T, remove bool) landedCase {
	t.Helper()
	c := mergeApp(t, remove, false)
	c.r.Engine.mu.Lock()
	r := c.r.Engine.recs[id(wire.ReviewCode, "APP-1")]
	ready := time.Date(2026, 9, 30, 9, 0, 0, 0, time.UTC)
	r.MergedAt, r.Landed, r.Backfilled, r.ReadyAt = nil, nil, false, &ready
	c.r.Engine.mu.Unlock()
	c.rows(mergeRow("APP-1", c.new, "main", "Merged app-1 into main", "mbp", nil))
	return c
}

func TestBackfillOldRecordMergedOutside(t *testing.T) {
	t.Parallel()
	c := oldRecord(t, true)
	if _, err := c.r.Backfill(context.Background(), wire.BackfillRequest{}); err != nil {
		t.Fatal(err)
	}
	rec := c.r.rec_("APP-1")
	if rec.MergedAt == nil || !rec.Backfilled || len(rec.Landed) != 1 || rec.Landed[0].Source != wire.LandedReflog ||
		rec.Landed[0].From != c.old || rec.Landed[0].To != c.new || rec.ReadyAt == nil {
		t.Fatalf("%+v", rec)
	}
}

func TestBackfillOldRecordWithGroupStays(t *testing.T) {
	t.Parallel()
	c := oldRecord(t, false)
	res, err := c.r.Backfill(context.Background(), wire.BackfillRequest{})
	if err != nil || len(res.Rows) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if rec := c.r.rec_("APP-1"); rec.MergedAt != nil || len(rec.Landed) != 0 {
		t.Fatalf("%+v", rec)
	}
}

func TestBackfillBusy(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	r := newRig(t, w.Root)
	r.Engine.back.Lock()
	defer r.Engine.back.Unlock()
	_, err := r.Backfill(context.Background(), wire.BackfillRequest{})
	var rf *server.Refusal
	if !errors.As(err, &rf) || rf.Kind != server.Conflict {
		t.Fatalf("%v", err)
	}
}
