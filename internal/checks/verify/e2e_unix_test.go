//go:build unix

package verify

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/proc"
)

// A real command through the real broker, key, ledger and runner.
func TestEndToEndRealCommand(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", "one\n")
	ledger, err := OpenLedger(filepath.Join(t.TempDir(), "verify.db"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	k := NewKeyer(NewGit(), noMiseTools(), t.TempDir())
	b := NewBroker(Options{Machine: "m", Slots: 1, Timeout: time.Minute, EnvNames: func() []string { return nil }},
		k, ledger, NewLogs(t.TempDir(), MaxLog), NewQueue(1), proc.Tree{}, &endRows{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil, nil)
	defer b.Close()
	ctx := context.Background()
	req := func(argv ...string) checks.VerifyRequest {
		return checks.VerifyRequest{Argv: argv, Dir: dir, Env: map[string]string{"PATH": "/usr/bin:/bin"}}
	}
	run := func(argv ...string) (checks.VerifyRunAnswer, checks.VerifyRun) {
		a, err := b.Request(ctx, req(argv...))
		if err != nil {
			t.Fatal(err)
		}
		r, err := waitEnd(ctx, b, a.Run.ID, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return a, r
	}
	a, r := run("true")
	if a.Answer != checks.VerifyRan || r.State != checks.VerifyPassed || r.Key == "" {
		t.Fatalf("true: %+v %+v", a, r)
	}
	if a2, _ := run("true"); a2.Answer != checks.VerifyCached || a2.Run.ID != a.Run.ID {
		t.Fatalf("second true: %+v", a2)
	}
	_, r = run("false")
	if r.State != checks.VerifyFailed || r.Exit == nil || *r.Exit != 1 {
		t.Fatalf("false: %+v", r)
	}
	// An edit gives a new key.
	write(t, dir, "a.txt", "two\n")
	if a3, _ := run("true"); a3.Answer != checks.VerifyRan {
		t.Fatalf("after an edit: %+v", a3)
	}
}
