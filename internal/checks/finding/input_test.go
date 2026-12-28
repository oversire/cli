package finding

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/fleet/fleettest"
)

func TestBookInputReadsWindowAndCoverage(t *testing.T) {
	now := t0.AddDate(0, 0, 40)
	db := fleettest.DB(t, t.TempDir())
	if err := ci.MoveBook(t.Context(), t.TempDir(), db, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	book := ci.NewBook(db, func() time.Time { return now })
	var runs []checks.CIRun
	for _, h := range history(spec{at: 40 * 24 * 60, minutes: 5}, spec{at: 5 * 24 * 60, minutes: 5}, spec{at: 20 * 24 * 60, minutes: 5}) {
		runs = append(runs, h.Run)
	}
	if err := book.PutRuns("acme/app", runs); err != nil {
		t.Fatal(err)
	}
	if err := book.PutHistoryDay("acme/app", t0.AddDate(0, 0, 20).Format("2006-01-02"), true, 0); err != nil {
		t.Fatal(err)
	}
	in, err := BookInput{Book: book}.Input(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Runs) != 2 || in.Days != WindowDays || !in.Covered["acme/app"].Equal(time.Date(2026, 5, 21, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %d runs, days %d, covered %v", len(in.Runs), in.Days, in.Covered)
	}
	if _, err := in.Ledger.Pushes("acme/app", now); !errors.Is(err, ErrNoLedger) {
		t.Fatalf("default ledger: %v", err)
	}
}

type fakeGit map[string]string

func (g fakeGit) Run(_ context.Context, dir string, args ...string) (string, error) {
	if out, ok := g[dir+"|"+strings.Join(args, " ")]; ok {
		return out, nil
	}
	return "", errors.New("no")
}

func TestGitWorkflowsReadsDefaultBranch(t *testing.T) {
	g := fakeGit{
		"/c/one|remote get-url origin":                     "git@github.com:acme/other.git\n",
		"/c/two|remote get-url origin":                     "https://github.com/Acme/App.git\n",
		"/c/two|show origin/main:.github/workflows/ci.yml": "timeout-minutes: 5",
	}
	wf := NewGitWorkflows(g, func(context.Context) []string { return []string{"/c/one", "/c/two"} })
	facts := wf.Bind(context.Background())
	if text, ok := facts.File("acme/app", ".github/workflows/ci.yml"); !ok || text != "timeout-minutes: 5" {
		t.Fatalf("got %q %v", text, ok)
	}
	if _, ok := facts.File("acme/app", ".github/workflows/none.yml"); ok {
		t.Fatal("a missing file must give ok false")
	}
	if _, ok := facts.File("acme/unknown", ".github/workflows/ci.yml"); ok {
		t.Fatal("an unknown repo must give ok false")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := wf.Bind(ctx).File("acme/app", ".github/workflows/ci.yml"); ok {
		t.Fatal("a stopped run must not read")
	}
}

type mdutil struct{ on string }

func (m mdutil) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	if exe != "mdutil" || len(args) != 2 || args[0] != "-s" {
		return nil, nil, errors.New("unexpected call")
	}
	if args[1] == m.on {
		return []byte(args[1] + ":\n\tIndexing enabled.\n"), nil, nil
	}
	return []byte(args[1] + ":\n\tIndexing disabled.\n"), nil, nil
}

func TestLocalMachineFacts(t *testing.T) {
	home := t.TempDir()
	sync := filepath.Join(home, "Sync")
	code := filepath.Join(home, "Code")
	for _, d := range []string{filepath.Join(sync, "app", ".build"), filepath.Join(code, "lib", "node_modules", "x"), filepath.Join(code, "lib", "src")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := filepath.Join(home, "config.xml")
	must(t, os.WriteFile(cfg, []byte(`<configuration><folder id="a" path="~/Sync"></folder><folder id="b" path=""></folder></configuration>`), 0o600))
	m := LocalMachine{Machine: "mbp", Home: home, Syncthing: cfg,
		Roots: func(context.Context) []string { return []string{sync, code} },
		Exec:  mdutil{code}}
	facts := m.Facts(context.Background())
	if len(facts) != 1 {
		t.Fatalf("got %+v", facts)
	}
	f := facts[0]
	if len(f.BuildDirs) != 2 || len(f.Synced) != 1 || f.Synced[0] != sync || len(f.Indexed) != 1 || f.Indexed[0] != code {
		t.Fatalf("got %+v", f)
	}
	if got := NewMachineSetup().Detect(Input{Machines: facts}); len(got) != 2 {
		t.Fatalf("detector gave %+v", got)
	}
	if got := (LocalMachine{Machine: "x", Home: home, Roots: func(context.Context) []string { return nil }}).Facts(context.Background()); got != nil {
		t.Fatalf("no checkouts gave %+v", got)
	}
}
