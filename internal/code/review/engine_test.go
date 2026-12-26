package review

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	coreapp "github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/internal/session"

	"github.com/oversire/cli/internal/core/proc"
)

func TestOneRepo(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Add the store", map[string]string{"store.go": "package lib\n\nfunc Store() {}\n"})
	w.Commit(filepath.Join(g, "app"), "Use the store\n\nItem: APP-2", map[string]string{"lib.go": "package lib\n\nfunc A() { Store() }\n"})
	r := newRig(t, w.Root)
	ctx := context.Background()

	page, err := r.List(ctx, "", Fold{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Reviews) != 1 {
		t.Fatalf("%+v", page.Reviews)
	}
	s := page.Reviews[0]
	if s.Key != "APP-1" || s.Kind != ReviewCode || s.State != ReviewReadyState || s.Group != ".wt/app-1" || s.Root != w.Root || s.Machine != "mbp" {
		t.Fatalf("%+v", s)
	}
	if s.Title != "Add the store" || !slices.Equal(s.Subitems, []string{"APP-2"}) || s.Session.State != ReviewSessionNone {
		t.Fatalf("title %q, subitems %v, session %+v", s.Title, s.Subitems, s.Session)
	}
	repo := s.Repos[0]
	if repo.Name != "app" || repo.Branch != "app-1" || repo.Base != "main" || repo.Ahead != 2 || repo.Behind != 0 ||
		repo.Merge != MergeFastForward || repo.Files != 2 || repo.Added != 4 || repo.Removed != 1 || repo.Dirty {
		t.Fatalf("%+v", repo)
	}
	if len(repo.Commits) != 2 || repo.Commits[0].Subject != "Use the store" || !slices.Equal(repo.Commits[0].Items, []string{"APP-2"}) {
		t.Fatalf("%+v", repo.Commits)
	}

	d, err := r.Get(ctx, "APP-1", "", Fold{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 2 || d.Files[0].Path != "lib.go" || d.Files[0].Status != code.FileModified || d.Files[1].Status != code.FileAdded {
		t.Fatalf("%+v", d.Files)
	}
	fd, err := r.Diff(ctx, "APP-1", "app", "lib.go", false)
	if err != nil {
		t.Fatal(err)
	}
	if fd.Status != code.FileModified || len(fd.Hunks) != 1 || fd.Hunks[0].Lines[3].Text != "func A() { Store() }" {
		t.Fatalf("%+v", fd)
	}
	if _, err := r.Diff(ctx, "APP-1", "app", "none.go", false); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}
	if _, err := r.Get(ctx, "APP-9", "", Fold{}); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}
}

func TestThreeReposWithLink(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	for _, n := range []string{"cli", "cloud", "oversire"} {
		w.Repo(n)
	}
	w.Write(filepath.Join(w.Root, "CLAUDE.md"), "rules\n")
	g := w.Group("os-5", "cli", "cloud", "oversire")
	if err := os.Symlink("../../CLAUDE.md", filepath.Join(g, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	w.Commit(filepath.Join(g, "cli"), "CLI part", map[string]string{"c.go": "package c\n"})
	w.Commit(filepath.Join(g, "oversire"), "App part", map[string]string{"a.swift": "let a = 1\n"})
	r := newRig(t, w.Root)

	gr, ok := findGroup([]string{w.Root}, "OS-5")
	if !ok || !slices.Equal(gr.Links, []string{"CLAUDE.md"}) || len(gr.Repos) != 3 {
		t.Fatalf("%+v", gr)
	}
	page, err := r.List(context.Background(), ReviewCode, Fold{})
	if err != nil || len(page.Reviews) != 1 {
		t.Fatal(err, page)
	}
	var names []string
	for _, x := range page.Reviews[0].Repos {
		names = append(names, x.Name)
	}
	// The merge order of the rig is oversire, cli, then the others.
	if !slices.Equal(names, []string{"oversire", "cli", "cloud"}) || page.Reviews[0].Repos[2].Ahead != 0 {
		t.Fatalf("%v %+v", names, page.Reviews[0].Repos)
	}
	if page.Reviews[0].Title != "App part" {
		t.Fatal(page.Reviews[0].Title)
	}
	d, err := r.Get(context.Background(), "OS-5", ReviewCode, Fold{})
	if err != nil || len(d.Files) != 2 {
		t.Fatal(err, d.Files)
	}
}

func TestBaseMoved(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"new.go": "package lib\n"})
	w.Commit(app, "Other work", map[string]string{"other.go": "package lib\n"})
	r := newRig(t, w.Root)
	s := list(t, r)[0]
	if s.Repos[0].Behind != 1 || s.Repos[0].Ahead != 1 || s.Repos[0].Merge != MergeRebase || s.State != ReviewReadyState {
		t.Fatalf("%+v", s.Repos[0])
	}
	// The diff starts at the merge base: the commit of main is not in it.
	d, _ := r.Get(context.Background(), "APP-1", "", Fold{})
	if len(d.Files) != 1 || d.Files[0].Path != "new.go" {
		t.Fatalf("%+v", d.Files)
	}
}

func TestConflictState(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Mine", map[string]string{"lib.go": "package lib\n\nfunc Mine() {}\n"})
	w.Commit(app, "Theirs", map[string]string{"lib.go": "package lib\n\nfunc Theirs() {}\n"})
	r := newRig(t, w.Root)
	s := list(t, r)[0]
	if s.Repos[0].Merge != MergeConflict || !slices.Equal(s.Repos[0].ConflictFiles, []string{"lib.go"}) {
		t.Fatalf("%+v", s.Repos[0])
	}
}

func TestUntrackedAndDirty(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Write(filepath.Join(g, "app", "notes.txt"), "one\ntwo\n")
	w.Write(filepath.Join(g, "app", "lib.go"), "package lib\n\nfunc A() { return }\n")
	r := newRig(t, w.Root)
	s := list(t, r)[0]
	if s.Repos[0].Ahead != 0 || !s.Repos[0].Dirty {
		t.Fatalf("%+v", s.Repos[0])
	}
	d, err := r.Get(context.Background(), "APP-1", "", Fold{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 2 || d.Files[0].Path != "lib.go" || d.Files[0].Untracked || !d.Files[1].Untracked || d.Files[1].Added != 2 {
		t.Fatalf("%+v", d.Files)
	}
	fd, err := r.Diff(context.Background(), "APP-1", "app", "notes.txt", false)
	if err != nil || fd.Status != code.FileAdded || len(fd.Hunks) != 1 || len(fd.Hunks[0].Lines) != 2 {
		t.Fatalf("%v %+v", err, fd)
	}
}

func TestRenameAndBinary(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	wt := filepath.Join(g, "app")
	w.Git(wt, "mv", "lib.go", "core.go")
	w.Commit(wt, "Rename and add an image", map[string]string{"i.png": "PNG\x00\x01\x02"})
	r := newRig(t, w.Root)
	d, err := r.Get(context.Background(), "APP-1", "", Fold{})
	if err != nil {
		t.Fatal(err)
	}
	var ren, bin ReviewFile
	for _, f := range d.Files {
		switch f.Path {
		case "core.go":
			ren = f
		case "i.png":
			bin = f
		}
	}
	if ren.Status != code.FileRenamed || ren.OldPath != "lib.go" || len(d.Files) != 2 {
		t.Fatalf("%+v", d.Files)
	}
	if !bin.Binary || bin.Status != code.FileAdded {
		t.Fatalf("%+v", bin)
	}
	fd, err := r.Diff(context.Background(), "APP-1", "app", "core.go", false)
	if err != nil || fd.Status != code.FileRenamed || fd.OldPath != "lib.go" {
		t.Fatalf("%v %+v", err, fd)
	}
	fd, err = r.Diff(context.Background(), "APP-1", "app", "i.png", false)
	if err != nil || !fd.Binary || len(fd.Hunks) != 0 {
		t.Fatalf("%v %+v", err, fd)
	}
}

func TestEmptyGroupNotListed(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	w.Group("app-1", "app")
	if err := os.MkdirAll(filepath.Join(w.Root, ".wt", "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, w.Root)
	if got := list(t, r); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestLimitedSessionIsBusy(t *testing.T) {
	r := newRig(t)
	rs := r.reviewSession(session.DaemonSession{ID: "s1", State: session.PhaseLimited, StateSince: r.Clock.Now()}, time.Time{})
	if rs.State != ReviewSessionWorking {
		t.Fatalf("%+v", rs)
	}
}

func TestSessionLookup(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	r := newRig(t, w.Root)
	now := r.Clock.Now()
	r.Book.Put(session.DaemonSession{ID: "other", Runtime: agent.RuntimeOrca, Harness: "claude", Cwd: w.Root, State: session.PhaseWorking, StateSince: now})
	r.Book.Put(session.DaemonSession{ID: "s1", Runtime: agent.RuntimeOrca, Harness: "claude", Terminal: "t1", Cwd: filepath.Join(g, "app"), Model: "opus",
		State: session.PhaseWorking, StateSince: now})
	s := list(t, r)[0]
	if s.State != ReviewWaiting || s.Session.ID != "s1" || s.Session.State != ReviewSessionWorking {
		t.Fatalf("%+v %+v", s, s.Session)
	}
	r.Book.Put(session.DaemonSession{ID: "s1", Runtime: agent.RuntimeOrca, Harness: "claude", Cwd: filepath.Join(g, "app"),
		State: session.PhaseWaiting, Reason: session.ReasonTurnEnd, StateSince: now})
	if s := list(t, r)[0]; s.State != ReviewReadyState || s.Session.State != ReviewSessionIdle || !s.Session.CanSend {
		t.Fatalf("%+v", s.Session)
	}
	r.Book.Put(session.DaemonSession{ID: "s1", Runtime: agent.RuntimeOrca, Harness: "claude", Cwd: filepath.Join(g, "app"),
		State: session.PhaseWaiting, Reason: session.ReasonQuestion, StateSince: now})
	if s := list(t, r)[0]; s.Session.State != ReviewSessionWorking {
		t.Fatalf("%+v", s.Session)
	}
	// The session goes from the book: the review knows it ended and keeps its agent.
	r.Book.Clear()
	if s := list(t, r)[0]; s.Session.State != ReviewSessionEnded || s.Session.ID != "s1" {
		t.Fatalf("%+v", s.Session)
	}
	r.mu.Lock()
	rec := r.recs[id(ReviewCode, "APP-1")]
	r.mu.Unlock()
	if rec.Agent == nil || rec.Agent.Launch.CLI != "claude" || rec.Agent.Runtime != agent.RuntimeOrca {
		t.Fatalf("%+v", rec.Agent)
	}

	// A plan session by its start key.
	r.Book.Put(session.DaemonSession{ID: "p1", Runtime: agent.RuntimeOversire, Harness: "codex", Key: "plan:APP-1", State: session.PhaseWorking, StateSince: now})
	if _, rs := r.sessionOf(ReviewPlan, "APP-1", ""); rs.ID != "p1" || rs.State != ReviewSessionWorking {
		t.Fatalf("%+v", rs)
	}
	r.Book.Put(session.DaemonSession{ID: "p1", Runtime: agent.RuntimeOversire, Harness: "codex", Key: "plan:APP-1", State: session.PhaseDone, StateSince: now})
	if _, rs := r.sessionOf(ReviewPlan, "APP-1", ""); rs.State != ReviewSessionEnded || rs.CanSend {
		t.Fatalf("%+v", rs)
	}
}

// OVERSIRE-1087: a plan comment goes to the Plan session of many items that holds the key.
func TestPlanReviewFindsASessionOfManyItems(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	root := t.TempDir()
	ctx := context.Background()
	for _, key := range []string{"CAR-1", "CAR-2", "CAR-3"} {
		_, _ = r.PutPlan(key, PlanDoc{Root: root, Blocks: []PlanBlock{{ID: "goal", Heading: "Goal", Markdown: "x"}}})
	}
	r.Book.Put(session.DaemonSession{ID: "p1", Runtime: agent.RuntimeOversire, Harness: "claude", Key: "plan:CAR-1+CAR-2", Cwd: root,
		State: session.PhaseWaiting, Reason: session.ReasonTurnEnd, StateSince: r.Clock.Now()})
	for _, key := range []string{"CAR-2", "CAR-1"} {
		_, _ = r.AddComment(ctx, key, CommentDraft{Anchor: Anchor{Block: "goal"}, Text: "Say why."})
		round, err := r.Submit(ctx, key, SubmitReview{Kind: ReviewPlan, Verdict: VerdictRequestChanges})
		if err != nil || round.Delivery != DeliverySent || round.Session != "p1" {
			t.Fatalf("%s: %v %+v", key, err, round)
		}
	}
	// A key that the shared session does not hold gets its own session.
	_, _ = r.AddComment(ctx, "CAR-3", CommentDraft{Anchor: Anchor{Block: "goal"}, Text: "Say who."})
	round, _ := r.Submit(ctx, "CAR-3", SubmitReview{Kind: ReviewPlan, Verdict: VerdictRequestChanges, Launch: &session.AgentLaunch{CLI: "claude"}})
	if round.Delivery != DeliveryNewSession || round.Error != "" || len(r.Launch.Reqs) != 1 || r.Launch.Reqs[0].Key != "plan:CAR-3" {
		t.Fatalf("%+v %+v", round, r.Launch.Reqs)
	}
}

func TestPlanReviewPrefersTheNewestSession(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	now := r.Clock.Now()
	r.Book.Put(session.DaemonSession{ID: "shared", Runtime: agent.RuntimeOversire, Harness: "claude", Key: "plan:CAR-1+CAR-2", State: session.PhaseWorking, StateSince: now})
	if _, rs := r.sessionOf(ReviewPlan, "CAR-2", ""); rs.ID != "shared" || rs.State != ReviewSessionWorking {
		t.Fatalf("%+v", rs)
	}
	// A one-item plan session that is newer wins.
	r.Book.Put(session.DaemonSession{ID: "p2", Runtime: agent.RuntimeOrca, Harness: "claude", Key: "plan:CAR-2", State: session.PhaseWaiting, StateSince: now})
	if _, rs := r.sessionOf(ReviewPlan, "CAR-2", ""); rs.ID != "p2" || rs.State != ReviewSessionIdle {
		t.Fatalf("%+v", rs)
	}
	if _, rs := r.sessionOf(ReviewPlan, "CAR-1", ""); rs.ID != "shared" {
		t.Fatalf("the shared session still takes CAR-1: %+v", rs)
	}
	if _, rs := r.sessionOf(ReviewCode, "CAR-1", ""); rs.State != ReviewSessionNone {
		t.Fatalf("a code review takes no plan session: %+v", rs)
	}
}

func list(t *testing.T, r *rig) []ReviewSummary {
	t.Helper()
	page, err := r.List(context.Background(), ReviewCode, Fold{})
	if err != nil {
		t.Fatal(err)
	}
	return page.Reviews
}

// numbered gives n lines "line 1".."line n", with text in place of the lines in change.
func numbered(n int, change map[int]string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		if t, ok := change[i]; ok {
			b.WriteString(t + "\n")
			continue
		}
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func TestFullDiff(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Commit(w.Repo("app"), "Add the file", map[string]string{"big.txt": numbered(100, nil)})
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Change two lines", map[string]string{"big.txt": numbered(100, map[int]string{10: "ten", 90: "ninety"})})
	r := newRig(t, w.Root)
	ctx := context.Background()

	fd, err := r.Diff(ctx, "APP-1", "app", "big.txt", true)
	if err != nil {
		t.Fatal(err)
	}
	if !fd.Full || len(fd.Hunks) != 1 || fd.Hunks[0].OldStart != 1 || len(fd.Hunks[0].Lines) != 102 {
		t.Fatalf("full %v, %d hunks, %+v", fd.Full, len(fd.Hunks), fd.Hunks[0].OldStart)
	}
	fd, err = r.Diff(ctx, "APP-1", "app", "big.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	if fd.Full || len(fd.Hunks) != 2 {
		t.Fatalf("full %v, %d hunks", fd.Full, len(fd.Hunks))
	}
}

func TestFullDiffOfAnUntrackedFile(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Touch", map[string]string{"lib.go": "package lib\n\nfunc B() {}\n"})
	w.Write(filepath.Join(g, "app", "new.txt"), numbered(50, nil))
	r := newRig(t, w.Root)

	fd, err := r.Diff(context.Background(), "APP-1", "app", "new.txt", true)
	if err != nil {
		t.Fatal(err)
	}
	if !fd.Full || len(fd.Hunks) != 1 || len(fd.Hunks[0].Lines) != 50 {
		t.Fatalf("%+v", fd)
	}
}

func TestFullDiffOfALongFileFallsBack(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	n := MaxFullDiffLines + 1
	w.Commit(w.Repo("app"), "Add the file", map[string]string{"long.txt": numbered(n, nil)})
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Change two lines", map[string]string{"long.txt": numbered(n, map[int]string{10: "ten", 20000: "end"})})
	r := newRig(t, w.Root)

	fd, err := r.Diff(context.Background(), "APP-1", "app", "long.txt", true)
	if err != nil {
		t.Fatal(err)
	}
	if fd.Full || fd.Truncated || len(fd.Hunks) != 2 || len(fd.Hunks[0].Lines) != 8 {
		t.Fatalf("full %v, truncated %v, %d hunks", fd.Full, fd.Truncated, len(fd.Hunks))
	}
}

func TestGroupRepos(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Add N", map[string]string{"n.go": "package lib\n"})
	gt := NewGit(proc.Local{})
	repos, ok, err := gt.GroupRepos(context.Background(), w.Root, "APP-1")
	if err != nil || !ok || len(repos) != 1 || repos[0].Ahead != 1 {
		t.Fatalf("%+v %v %v", repos, ok, err)
	}
	if _, ok, err := gt.GroupRepos(context.Background(), w.Root, "APP-2"); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestEngineFolders(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	root1 := w.Repo("a")
	root2 := w.Repo("b")
	out := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	realOut, err := filepath.EvalSymlinks(out)
	if err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(root1, "elsewhere")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	parent := reviewtest.Bound("P-1", w.Root, "elsewhere")
	parent.Mode = binding.WorktreeParent
	r := boundRig(t, reviewtest.Bindings{
		"X-1": reviewtest.Bound("X-1", w.Root, ".wt/x-1"),
		"X-2": reviewtest.Bound("X-2", w.Root, realOut),
		"X-3": reviewtest.Bound("X-3", root1, "elsewhere"),
		"P-1": parent,
	}, root1, root2)
	got := r.Folders(context.Background())
	want := []string{realOut, root1, root2}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("Folders() = %v, want %v", got, want)
	}
}

func TestRepoPath(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	r := newRig(t, w.Root)
	page := list(t, r)
	if len(page) != 1 || len(page[0].Repos) != 1 {
		t.Fatalf("%+v", page)
	}
	if got, want := page[0].Repos[0].Path, filepath.Join(g, "app"); got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}

	// A single group gives the group folder.
	w2 := reviewtest.NewWS(t)
	app2 := w2.Repo("app")
	dir := filepath.Join(t.TempDir(), "quick-fix")
	w2.Git(app2, "worktree", "add", "-q", "-b", "quick-fix", dir, "main")
	w2.Commit(dir, "Fix", map[string]string{"n.go": "package lib\n"})
	r2 := boundRig(t, reviewtest.Bindings{"X-2": reviewtest.Bound("X-2", w2.Root, dir)}, w2.Root)
	page2 := list(t, r2)
	if len(page2) != 1 || len(page2[0].Repos) != 1 || page2[0].Repos[0].Path != dir {
		t.Fatalf("%+v", page2)
	}
}
