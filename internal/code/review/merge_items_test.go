package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	coreapp "github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/gitwatch"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/internal/session"
)

func itemsOf(res MergeResult) []string {
	var out []string
	for _, r := range res.Repos {
		out = append(out, r.Item+":"+string(r.Result))
	}
	return out
}

func TestMergeItemsOrder(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401", "oversire-402")
	r := boundRig(t, reviewtest.Family(w.Root), w.Root)
	res, err := r.Merge(context.Background(), "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-400", "OVERSIRE-402", "OVERSIRE-401"}})
	if err != nil || !res.Merged || res.Error != "" {
		t.Fatalf("%v %+v", err, res)
	}
	want := []string{"OVERSIRE-401:merged", "OVERSIRE-402:rebased", "OVERSIRE-400:rebased"}
	if got := itemsOf(res); !slices.Equal(got, want) {
		t.Fatal(got)
	}
	log := strings.Split(w.Git(filepath.Join(w.Root, "app"), "log", "--format=%s", "-3", "main"), "\n")
	if !slices.Equal(log, []string{"Work on oversire-400", "Work on oversire-402", "Work on oversire-401"}) {
		t.Fatal(log)
	}
	for _, k := range []string{"OVERSIRE-400", "OVERSIRE-401", "OVERSIRE-402"} {
		if r.mergedAt(k) == nil {
			t.Fatal(k, "not merged")
		}
	}
}

func TestMergeItemsRebaseAfterSibling(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401")
	r := boundRig(t, reviewtest.Family(w.Root), w.Root)
	res, err := r.Merge(context.Background(), "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-400", "OVERSIRE-401"}})
	if err != nil || !res.Merged || res.Repos[1].Result != MergeRebased {
		t.Fatalf("%v %+v", err, res)
	}
	app := filepath.Join(w.Root, "app")
	if w.Git(app, "rev-parse", "main") != w.Git(filepath.Join(w.Root, ".wt", "oversire-400", "app"), "rev-parse", "HEAD") {
		t.Fatal("the parent is not on the new base")
	}
}

func TestMergeItemsAllOrNone(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	for _, k := range []string{"oversire-400", "oversire-401", "oversire-402"} {
		g := w.Group(k, "app")
		w.Commit(filepath.Join(g, "app"), "Work on "+k, map[string]string{"lib.go": "package lib\n\n// " + k + "\n"})
	}
	old := w.Git(app, "rev-parse", "main")
	r := boundRig(t, reviewtest.Family(w.Root), w.Root)
	ctx := context.Background()
	res, err := r.Merge(ctx, "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-401", "OVERSIRE-402", "OVERSIRE-400"}, RemoveGroup: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || res.Removed || !strings.HasPrefix(res.Error, "OVERSIRE-402: app: ") {
		t.Fatalf("%+v", res)
	}
	if got := itemsOf(res); !slices.Equal(got, []string{"OVERSIRE-401:skipped", "OVERSIRE-402:conflict", "OVERSIRE-400:skipped"}) {
		t.Fatal(got)
	}
	if w.Git(app, "rev-parse", "main") != old {
		t.Fatal("the base did not go back")
	}
	d, err := r.Get(ctx, "OVERSIRE-402", "", Fold{})
	if err != nil || d.Summary.State != ReviewConflict {
		t.Fatal(err, d.Summary.State)
	}
	for _, k := range []string{"OVERSIRE-400", "OVERSIRE-401", "OVERSIRE-402"} {
		if r.mergedAt(k) != nil {
			t.Fatal(k, "merged")
		}
	}
}

func TestMergeItemsCheckFirst(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401")
	app := filepath.Join(w.Root, "app")
	old := w.Git(app, "rev-parse", "main")
	r := boundRig(t, reviewtest.Family(w.Root), w.Root)
	r.Book.Put(reviewtest.Session("s1", session.PhaseWorking, r.Clock.Now(), filepath.Join(w.Root, ".wt", "oversire-401", "app")))
	_, err := r.Merge(context.Background(), "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-400", "OVERSIRE-401"}})
	if !kindIs(err, coreapp.Conflict) || !strings.HasPrefix(err.Error(), "OVERSIRE-401: ") {
		t.Fatal(err)
	}
	if w.Git(app, "rev-parse", "main") != old {
		t.Fatal("merged after a failed check")
	}
}

func TestMergeItemsBadItem(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401")
	bs := reviewtest.Family(w.Root)
	bs["OVERSIRE-403"] = reviewtest.Child("OVERSIRE-403", "OVERSIRE-400", w.Root, ".wt/oversire-403")
	r := boundRig(t, bs, w.Root)
	ctx := context.Background()
	if _, err := r.Merge(ctx, "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-400", "OVERSIRE-9"}}); !kindIs(err, coreapp.Invalid) ||
		err.Error() != "OVERSIRE-9 is not a sub-item of OVERSIRE-400." {
		t.Fatal(err)
	}
	if _, err := r.Merge(ctx, "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-403"}}); !kindIs(err, coreapp.NotFound) {
		t.Fatal(err)
	}
}

func TestMergeItemsEvents(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401", "oversire-402")
	r := boundRig(t, reviewtest.Family(w.Root), w.Root)
	if _, err := r.Merge(context.Background(), "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-400", "OVERSIRE-401", "OVERSIRE-402"}}); err != nil {
		t.Fatal(err)
	}
	shipped := map[string]string{}
	merges := map[string]bool{}
	for _, d := range r.Rows() {
		switch d.Kind {
		case KindItemShipped:
			shipped[d.Item] = d.ParentItem
		case gitwatch.KindGitMerge:
			merges[d.ID] = true
		}
	}
	if len(shipped) != 3 || shipped["OVERSIRE-401"] != "OVERSIRE-400" || shipped["OVERSIRE-402"] != "OVERSIRE-400" || shipped["OVERSIRE-400"] != "" {
		t.Fatalf("%+v", shipped)
	}
	if len(merges) != 3 {
		t.Fatalf("%+v", merges)
	}
}

func TestMergeItemsSharedRemove(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400")
	bs := reviewtest.Family(w.Root)
	shared := reviewtest.Child("OVERSIRE-401", "OVERSIRE-400", w.Root, ".wt/oversire-400")
	shared.Mode = binding.WorktreeParent
	bs["OVERSIRE-401"] = shared
	r := boundRig(t, bs, w.Root)
	res, err := r.Merge(context.Background(), "OVERSIRE-400", MergeRequest{Items: []string{"OVERSIRE-401", "OVERSIRE-400"}, RemoveGroup: true})
	if err != nil || !res.Merged || !res.Removed || res.Error != "" || len(res.Repos) != 1 || res.Repos[0].Item != "OVERSIRE-400" {
		t.Fatalf("%v %+v", err, res)
	}
	if _, err := os.Stat(filepath.Join(w.Root, ".wt", "oversire-400")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestHeadsRestore(t *testing.T) {
	t.Parallel()
	w := reviewtest.NewWS(t)
	app := w.Repo("app")
	a := w.Git(app, "rev-parse", "HEAD")
	b := w.Commit(app, "B", map[string]string{"b.go": "package lib\n"})
	w.Commit(app, "C", map[string]string{"c.go": "package lib\n"})
	var hs heads
	hs.keep(app, a)
	hs.keep(app, b)
	r := newRig(t, w.Root)
	if failed := hs.restore(context.Background(), r.d.Git); len(failed) != 0 {
		t.Fatal(failed)
	}
	if w.Git(app, "rev-parse", "HEAD") != a {
		t.Fatal("not back at the first head")
	}
}

func TestMergeItemsSkipsCaller(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401")
	r := boundRig(t, reviewtest.Family(w.Root), w.Root)
	s := reviewtest.Session("s-land", session.PhaseWorking, r.Clock.Now(), w.Root)
	s.Key, s.HarnessSession = "work:OVERSIRE-400", "h1"
	r.Book.Put(s)
	res, err := r.Merge(context.Background(), "OVERSIRE-400", MergeRequest{
		Items: []string{"OVERSIRE-401", "OVERSIRE-400"}, Caller: &session.MergeCaller{HarnessSession: "h1"}})
	if err != nil || !res.Merged {
		t.Fatalf("%v %+v", err, res)
	}
	if got, want := itemsOf(res), []string{"OVERSIRE-401:merged", "OVERSIRE-400:rebased"}; !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
