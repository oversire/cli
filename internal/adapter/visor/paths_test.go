//go:build !windows

package visor

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/vendors"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestChangedPaths(t *testing.T) {
	t.Parallel()
	repo := gitRepo(t)
	write(t, filepath.Join(repo, "a.txt"), "a")
	write(t, filepath.Join(repo, "src", "b.txt"), "b")
	write(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	gitOut(t, repo, "add", ".")
	gitOut(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "files")
	dir := filepath.Join(t.TempDir(), "APP-1")
	gitOut(t, repo, "worktree", "add", "-b", "app-1", dir)
	ctx := context.Background()
	write(t, filepath.Join(dir, "src", "b.txt"), "changed")        // a change, not committed
	write(t, filepath.Join(dir, "new", "c.txt"), "c")              // a new file
	write(t, filepath.Join(dir, "x.log"), "ignored")               // ignored
	if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil { // a delete
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "d.txt"), "d")
	gitOut(t, dir, "add", "d.txt")
	gitOut(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "d") // a commit on the branch
	// Git quotes such names without -z: one is in the diff, one is untracked.
	write(t, filepath.Join(dir, "é d.txt"), "e")
	gitOut(t, dir, "add", "é d.txt")
	write(t, filepath.Join(dir, " new\nline.txt"), "n")
	// A new commit on the base does not count.
	write(t, filepath.Join(repo, "main.txt"), "m")
	gitOut(t, repo, "add", ".")
	gitOut(t, repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "main")

	got, err := proc.NewGit(proc.Local{}).Changed(ctx, repo, dir)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{" new\nline.txt", "a.txt", "d.txt", "new/c.txt", "src/b.txt", "é d.txt"}
	if !slices.Equal(got, want) {
		t.Errorf("paths %v, want %v", got, want)
	}
}

type reportedPaths struct {
	Order string
	Paths session.ChangedPaths
}

type pathsRecorder struct {
	recorder
	pmu   sync.Mutex
	paths []reportedPaths
}

func (r *pathsRecorder) ReportPaths(order string, p session.ChangedPaths) {
	r.pmu.Lock()
	r.paths = append(r.paths, reportedPaths{Order: order, Paths: p})
	r.pmu.Unlock()
}

func (r *pathsRecorder) all() []reportedPaths {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	return slices.Clone(r.paths)
}

func TestTurnReportsChangedPathsOnce(t *testing.T) {
	t.Parallel()
	f := setup(t, chat, Options{})
	rec := &pathsRecorder{}
	f.rt.report = rec
	item := session.ItemRef{Project: session.ProjectRef{Account: vendors.AccountID{Provider: "plane", ID: "ocral"}, ID: "p1", Key: "APP"}, ID: "i9", Key: "APP-9", URL: "u"}
	st, err := f.rt.Launch(context.Background(), runtime.Order{ID: "o9"}, session.LaunchRequest{Repo: f.repo, Item: &item, Agent: "fake", Prompt: "go"})
	ref := st.Session
	if err != nil {
		t.Fatal(err)
	}
	rec.wait(t, ref.ID, session.SessionWaitingInput)
	dir := f.workdir(t, "APP-9").Path
	write(t, filepath.Join(dir, "x.go"), "x")
	turn := func(text string) {
		t.Helper()
		if err := f.rt.Send(context.Background(), session.SendPayload{Session: ref, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	turn("two")
	waitFor(t, func() bool { return len(rec.all()) == 1 })
	turn("three")
	time.Sleep(300 * time.Millisecond)
	got := rec.all()
	if len(got) != 1 {
		t.Fatalf("reports %d, want 1: %+v", len(got), got)
	}
	p := got[0]
	if p.Order != "o9" || p.Paths.ID != "ocral/p1/i9" || p.Paths.Subject.Kind != "item" || !slices.Equal(p.Paths.Paths, []string{"x.go"}) {
		t.Errorf("paths %+v", p)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout")
}
