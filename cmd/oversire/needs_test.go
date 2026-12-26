package main

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/flow/runbook"
	"github.com/oversire/cli/internal/notify/needs"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/store"
)

func TestNeeds(t *testing.T) {
	c, out, _ := testCLI(t, "")
	log, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), store.Shapes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	at := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	book := needs.NewBook(needs.Sources{
		Questions: func(context.Context) []needs.Question {
			return []needs.Question{{ID: "q1", Key: "A-1", Text: "Which port?", At: at}}
		},
		Runbooks: func(context.Context) []runbook.RunbookRun { return nil },
		Sessions: func(context.Context) []session.DaemonSession { return nil },
		Statuses: func() []aijobs.Record { return nil },
		AIReads:  func() bool { return true },
		Item:     func(string) (needs.Item, bool) { return needs.Item{}, false },
		Parents:  func() []needs.Parent { return nil },
		Repos:    func() []needs.Repo { return nil },
		Ignored:  func() map[string]checks.IgnoredFailure { return nil },
		User:     func() string { return "" },
		Mentions: func() []needs.Mention { return nil },
		Snoozes:  fleet.NewCollection[work.Snooze](log, "snoozes", func() string { return "mbp" }),
	}, func() time.Time { return at })
	mux := http.NewServeMux()
	for _, r := range webserver.NeedsRoutes(book, func(h http.HandlerFunc) http.HandlerFunc { return h }) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	fakeDaemon(t, c, mux)
	id := "question|A-1|1798070400"
	for _, step := range []struct {
		args, want string
	}{
		{"needs ls", "Which port?"},
		{"needs ls --json", `"page": "needs/q1"`},
		{"needs snooze " + id + " --hours 2", "Snoozed " + id + "."},
		{"needs ls", "Nothing waits for you."},
	} {
		out.Reset()
		if err := c.dispatch(context.Background(), strings.Fields(step.args)); err != nil {
			t.Fatalf("%s: %v", step.args, err)
		}
		if !strings.Contains(out.String(), step.want) {
			t.Fatalf("%s:\n%s\nwant %s", step.args, out, step.want)
		}
	}
	if err := c.dispatch(context.Background(), []string{"needs", "snooze", "A-1"}); err == nil || !strings.Contains(err.Error(), "the id of a row") {
		t.Fatalf("err = %v", err)
	}
}
