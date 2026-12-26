package agentaccount

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
)

func TestLedgerKeepsAcksOverRestart(t *testing.T) {
	tl, _ := twoWindows(t)
	if _, err := tl.SetLevels(context.Background(), agent.AgentLimitLevels{WarnAt: 75, HighAt: 95}, human); err != nil {
		t.Fatal(err)
	}
	if _, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{}, human); err != nil {
		t.Fatal(err)
	}
	before := tl.Page()
	tl.open()
	after := tl.Page()
	if after.Levels != before.Levels || len(after.Acks) != 1 || after.Acks[0].Window != "five_hour" || len(after.Accounts) != 1 {
		t.Fatalf("after a restart: %+v", after)
	}
	// Windows has no Unix file modes.
	if info, err := os.Stat(tl.path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("file mode %v %v", info.Mode(), err)
	}

	// The crossing is kept: the same use writes no row again.
	tl.rows()
	tl.now = t0.Add(5 * time.Minute)
	tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(82, ptr(t0.Add(2*time.Hour)))))
	if rows := tl.rows(); len(rows) != 0 {
		t.Fatalf("rows after a restart %v", kinds(rows))
	}
}

func TestLedgerNewAndBadFile(t *testing.T) {
	tl := newTestLedger(t)
	if _, err := os.Stat(tl.path); err != nil {
		t.Fatalf("a new ledger writes its file: %v", err)
	}
	if err := os.WriteFile(tl.path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	tl.open()
	page := tl.Page()
	if page.Levels != agent.DefaultAgentLimitLevels || len(page.Acks) != 0 || page.Accounts == nil || page.Acks == nil {
		t.Fatalf("page %+v", page)
	}
	if !strings.Contains(tl.logs.String(), "not valid") {
		t.Fatalf("log %q", tl.logs.String())
	}
}
