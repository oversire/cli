package review

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	coreapp "github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/internal/core/event"
)

// codeRig is a group app-1 with one commit that adds n.go, and a rig on its root.
func codeRig(t *testing.T) (*reviewtest.WS, *rig, string) {
	t.Helper()
	w, g := reviewtest.CodeWS(t)
	return w, newRig(t, w.Root), g
}

func TestCommentRules(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
	ctx := context.Background()
	for name, d := range map[string]CommentDraft{
		"no repo":     {Anchor: Anchor{Path: "n.go", Line: 1}, Text: "x"},
		"no line":     {Anchor: Anchor{Repo: "app", Path: "n.go"}, Text: "x"},
		"bad side":    {Anchor: Anchor{Repo: "app", Path: "n.go", Line: 1, Side: "left"}, Text: "x"},
		"from > line": {Anchor: Anchor{Repo: "app", Path: "n.go", Line: 1, From: 3}, Text: "x"},
		"no text":     {Anchor: Anchor{Repo: "app", Path: "n.go", Line: 1}, Text: "  "},
		"long text":   {Anchor: Anchor{Repo: "app", Path: "n.go", Line: 1}, Text: strings.Repeat("x", MaxText+1)},
	} {
		if _, err := r.AddComment(ctx, "APP-1", d); !kindIs(err, coreapp.Invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := r.AddComment(ctx, "APP-1", CommentDraft{Anchor: Anchor{Repo: "app", Path: "x.go", Line: 1}, Text: "x"}); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}
	if _, err := r.AddComment(ctx, "APP-1", CommentDraft{Anchor: Anchor{Block: "goal"}, Text: "x"}); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}

	c, err := r.AddComment(ctx, "APP-1", CommentDraft{Anchor: Anchor{Repo: "app", Path: "n.go", Line: 5, From: 3}, Text: "Join them."})
	if err != nil || c.Excerpt != "func N() {}\n\nfunc M() {}" || c.State != CommentPending {
		t.Fatalf("%v %+v", err, c)
	}
	if c, err = r.EditComment("APP-1", c.ID, CommentEdit{Text: "Join N and M."}); err != nil || c.Text != "Join N and M." || c.UpdatedAt == nil {
		t.Fatalf("%v %+v", err, c)
	}
	if _, err := r.Reply("APP-1", c.ID, CommentReply{Text: "Done."}); !kindIs(err, coreapp.Conflict) {
		t.Fatal(err)
	}
	gone, _ := r.AddComment(ctx, "APP-1", CommentDraft{Anchor: Anchor{Repo: "app", Path: "n.go", Line: 1}, Text: "Drop."})
	if err := r.DeleteComment("APP-1", gone.ID, ReviewPlan); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}
	if err := r.DeleteComment("APP-1", gone.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteComment("APP-1", gone.ID, ""); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}

	if _, err := r.Submit(ctx, "APP-1", SubmitReview{Verdict: VerdictApprove}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.EditComment("APP-1", c.ID, CommentEdit{Text: "Later."}); !kindIs(err, coreapp.Conflict) {
		t.Fatal(err)
	}
	if err := r.DeleteComment("APP-1", c.ID, ""); !kindIs(err, coreapp.Conflict) {
		t.Fatal(err)
	}
	if s := list(t, r)[0]; s.Unanswered != 1 || s.Pending != 0 || s.Round != 1 {
		t.Fatalf("%+v", s)
	}
	a, err := r.Reply("APP-1", c.ID, CommentReply{Text: "Joined."})
	if err != nil || a.State != CommentAnswered || a.Reply != "Joined." || a.AnsweredAt == nil || a.Round != 1 {
		t.Fatalf("%v %+v", err, a)
	}
	if s := list(t, r)[0]; s.Unanswered != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestReadyConflict(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Mine", map[string]string{"lib.go": "package lib\n\nfunc Mine() {}\n"})
	w.Commit(app, "Theirs", map[string]string{"lib.go": "package lib\n\nfunc Theirs() {}\n"})
	r := newRig(t, w.Root)
	if s := list(t, r)[0]; s.State != ReviewReadyState {
		t.Fatal(s.State)
	}
	s, err := r.Ready(context.Background(), "app-1", ReviewReady{})
	if !kindIs(err, coreapp.Invalid) {
		t.Fatal(err, s)
	}
	if s, err = r.Ready(context.Background(), "APP-1", ReviewReady{Note: "Done."}); err != nil || s.State != ReviewConflict {
		t.Fatal(err, s.State)
	}
	if s := list(t, r)[0]; s.State != ReviewConflict || s.Note != "Done." || s.ReadyAt == nil {
		t.Fatalf("%+v", s)
	}
	if !slices.Equal(r.eventNames(), []string{EventReviewReady}) {
		t.Fatal(r.eventNames())
	}
	if _, err := r.Ready(context.Background(), "APP-2", ReviewReady{}); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}
}

func TestPlan(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	root := t.TempDir()
	ctx := context.Background()
	p := PlanDoc{Key: "APP-1", Version: 1, Title: "Plan", Root: root, Blocks: []PlanBlock{
		{ID: "goal", Heading: "Goal", Markdown: "Ship it."},
		{ID: "steps", Heading: "Steps", Markdown: "1. Do."},
	}, Subitems: []PlanSubitem{{Key: "APP-2", Title: "Store"}, {Title: "Routes"}}}
	for name, bad := range map[string]PlanDoc{
		"relative root": {Root: "plans", Blocks: p.Blocks},
		"no blocks":     {Root: root},
		"bad id":        {Root: root, Blocks: []PlanBlock{{ID: "Goal"}}},
		"same id":       {Root: root, Blocks: []PlanBlock{{ID: "a"}, {ID: "a"}}},
		"other key":     {Key: "APP-9", Root: root, Blocks: p.Blocks},
	} {
		if _, err := r.PutPlan("APP-1", bad); !kindIs(err, coreapp.Invalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := r.Ready(ctx, "APP-1", ReviewReady{Kind: ReviewPlan}); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}
	got, err := r.PutPlan("APP-1", p)
	if err != nil || got.Version != 1 {
		t.Fatal(err, got)
	}
	if got, _ = r.PutPlan("APP-1", p); got.Version != 2 {
		t.Fatal(got.Version)
	}
	s, err := r.Ready(ctx, "APP-1", ReviewReady{Kind: ReviewPlan, Note: "Two blocks."})
	if err != nil || s.Kind != ReviewPlan || s.Title != "Plan" || s.Root != root || !slices.Equal(s.Subitems, []string{"APP-2"}) {
		t.Fatalf("%v %+v", err, s)
	}
	if row, ok := r.Row(KindReviewReady); !ok || row.Summary != "Plan ready for review: Two blocks." || row.ActorType != event.ActorAgent || row.Item != "APP-1" {
		t.Fatalf("%+v", row)
	}
	// A key with only a plan is a plan review without the kind.
	c, err := r.AddComment(ctx, "APP-1", CommentDraft{Anchor: Anchor{Block: "steps"}, Text: "Add tests."})
	if err != nil || c.Excerpt != "Steps" {
		t.Fatalf("%v %+v", err, c)
	}
	if _, err := r.AddComment(ctx, "APP-1", CommentDraft{Anchor: Anchor{Block: "none"}, Text: "x"}); !kindIs(err, coreapp.Invalid) {
		t.Fatal(err)
	}
	d, err := r.Get(ctx, "APP-1", "", Fold{})
	if err != nil || d.Plan == nil || d.Plan.Version != 2 || len(d.Comments) != 1 || d.Summary.Pending != 1 {
		t.Fatalf("%v %+v", err, d)
	}
	page, _ := r.List(ctx, ReviewPlan, Fold{})
	if len(page.Reviews) != 1 {
		t.Fatal(page.Reviews)
	}
	// An approved plan leaves the list. A new plan brings it back.
	if _, err := r.Submit(ctx, "APP-1", SubmitReview{Kind: ReviewPlan, Verdict: VerdictApprove}); err != nil {
		t.Fatal(err)
	}
	if page, _ = r.List(ctx, "", Fold{}); len(page.Reviews) != 0 {
		t.Fatal(page.Reviews)
	}
	r.Clock.Add(time.Minute)
	_, _ = r.PutPlan("APP-1", p)
	if page, _ = r.List(ctx, "", Fold{}); len(page.Reviews) != 1 {
		t.Fatal(page.Reviews)
	}
}

func TestStoreKeepsReviews(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-1", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n\nfunc N() {}\n"})
	other := t.TempDir()
	r := newRig(t)
	ctx := context.Background()
	// The root comes only from the hand-off.
	if _, err := r.Ready(ctx, "APP-1", ReviewReady{Root: w.Root, Note: "One."}); err != nil {
		t.Fatal(err)
	}
	c, err := r.AddComment(ctx, "APP-1", CommentDraft{Anchor: Anchor{Repo: "app", Path: "n.go", Line: 3}, Text: "Name it."})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(c.ID, "c_") || len(c.ID) != 10 || c.Excerpt != "func N() {}" || c.Round != 1 {
		t.Fatalf("%+v", c)
	}
	if err := r.MarkViewed(ctx, "APP-1", ViewedMark{Repo: "app", Path: "n.go", Viewed: true}); err != nil {
		t.Fatal(err)
	}

	r2 := r.engine(other)
	d, err := r2.Get(ctx, "APP-1", "", Fold{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Comments) != 1 || d.Comments[0].ID != c.ID || !d.Files[0].Viewed || d.Summary.Note != "One." {
		t.Fatalf("%+v", d)
	}
	if roots := r2.allRoots(ctx); !slices.Equal(roots, slices.Sorted(slices.Values([]string{other, w.Root}))) {
		t.Fatal(roots)
	}
}

func TestAChangeClearsTheViewedMark(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	g := w.Group("app-2", "app")
	w.Commit(filepath.Join(g, "app"), "Work", map[string]string{"n.go": "package lib\n"})
	r := newRig(t, w.Root)
	ctx := context.Background()
	if err := r.MarkViewed(ctx, "APP-2", ViewedMark{Repo: "app", Path: "n.go", Viewed: true}); err != nil {
		t.Fatal(err)
	}
	if d, err := r.Get(ctx, "APP-2", "", Fold{}); err != nil || !d.Files[0].Viewed || d.Files[0].ViewedStale {
		t.Fatalf("%+v %v", d.Files, err)
	}
	if _, ok := r.Row(KindReviewViewed); !ok {
		t.Fatal("no review.viewed row")
	}

	w.Write(filepath.Join(g, "app", "n.go"), "package lib\n\nfunc M() {}\n")
	d, err := r.Get(ctx, "APP-2", "", Fold{})
	if err != nil || d.Files[0].Viewed || !d.Files[0].ViewedStale {
		t.Fatalf("%+v %v", d.Files, err)
	}
	if row, ok := r.Row(KindReviewUnviewed); !ok || row.ActorType != event.ActorSystem {
		t.Fatalf("%+v", row)
	}

	// The tag stays until the user marks the file again.
	if d, _ = r.Get(ctx, "APP-2", "", Fold{}); !d.Files[0].ViewedStale {
		t.Fatalf("%+v", d.Files)
	}
	if err := r.MarkViewed(ctx, "APP-2", ViewedMark{Repo: "app", Path: "n.go", Viewed: true}); err != nil {
		t.Fatal(err)
	}
	if d, _ = r.Get(ctx, "APP-2", "", Fold{}); !d.Files[0].Viewed || d.Files[0].ViewedStale {
		t.Fatalf("%+v", d.Files)
	}
}

func prOf(folder, branch, head string, n int, state PRState) ReviewPR {
	return ReviewPR{Repo: "acme/" + folder, Folder: folder, Number: n, URL: "https://github.com/acme/" + folder + "/pull/" + strconv.Itoa(n),
		Branch: branch, Base: "main", HeadSHA: head, State: state}
}

func TestReadyStoresPRs(t *testing.T) {
	t.Parallel()
	w, r, g := codeRig(t)
	ctx := context.Background()
	head := w.Git(filepath.Join(g, "app"), "rev-parse", "HEAD")
	pr := prOf("app", "app-1/work", head, 7, PROpen)
	s, err := r.Ready(ctx, "APP-1", ReviewReady{Note: "PR open.", Mode: ReviewModePR, PRs: []ReviewPR{pr}})
	if err != nil || s.Mode != ReviewModePR || !reflect.DeepEqual(s.PRs, []ReviewPR{pr}) {
		t.Fatalf("%v %+v", err, s)
	}
	// A new engine on the same store reads them again.
	d, err := r.engine(w.Root).Get(ctx, "APP-1", "", Fold{})
	if err != nil || d.Summary.Mode != ReviewModePR || len(d.Summary.PRs) != 1 {
		t.Fatalf("%v %+v", err, d.Summary)
	}
	row, ok := r.Row(KindReviewReady)
	if !ok {
		t.Fatal("no review.ready row")
	}
	var p struct {
		Mode string `json:"mode"`
		PRs  []int  `json:"prs"`
	}
	if err := json.Unmarshal(row.Payload, &p); err != nil || p.Mode != "pr" || !slices.Equal(p.PRs, []int{7}) {
		t.Fatalf("%v %s", err, row.Payload)
	}
	cat, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if probs := cat.Problems(row); len(probs) > 0 {
		t.Fatal(probs)
	}
	// A local hand-off clears them.
	if s, err = r.Ready(ctx, "APP-1", ReviewReady{}); err != nil || s.Mode != "" || s.PRs != nil {
		t.Fatalf("%v %+v", err, s)
	}
	if _, err := r.Ready(ctx, "APP-1", ReviewReady{Mode: "x"}); !kindIs(err, coreapp.Invalid) {
		t.Fatal(err)
	}
}
