package actions

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/vendors"
)

// TestLive reads oversire/cli with the gh login. It writes nothing.
func TestLive(t *testing.T) {
	if os.Getenv("OVERSIRE_LIVE") != "1" {
		t.Skip("set OVERSIRE_LIVE=1")
	}
	ctx := context.Background()
	a := account()
	a.Values["repos"] = "oversire/cli"
	c := New(a, github.Env{Runner: proc.Local{}, Gates: vendors.NewGates(vendors.GatesOptions{}),
		CacheDir: t.TempDir(), Now: time.Now, Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))})

	runs, err := c.Runs(ctx, checks.RunQuery{Repo: c.RepoRef("oversire/cli"), Limit: 5})
	if err != nil || len(runs) == 0 {
		t.Fatal(len(runs), err)
	}
	repo := c.RepoRef("oversire/cli")
	ref := checks.RunRef{Account: c.Account(), Repo: &repo, ID: runs[0].ID, Attempt: 1}
	for _, run := range runs {
		if run.Status == "completed" {
			ref.ID = run.ID
			break
		}
	}
	jobs, err := c.Jobs(ctx, ref)
	if err != nil || len(jobs) == 0 {
		t.Fatal(len(jobs), err)
	}
	for _, j := range jobs {
		if j.Status == "completed" && j.Conclusion != "skipped" {
			text, err := c.Log(ctx, checks.JobRef{Run: ref, ID: j.ID})
			if err != nil || text == "" || len(text) > tailBytes {
				t.Fatal(len(text), err)
			}
			break
		}
	}
	first, err := c.Poll(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Poll(ctx, first.Cursor); err != nil {
		t.Fatal(err)
	}
}
