package agentaccount

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
	// The crossing is kept: the same use writes no row again.
	tl.rows()
	tl.now = t0.Add(5 * time.Minute)
	tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(82, ptr(t0.Add(2*time.Hour)))))
	if rows := tl.rows(); len(rows) != 0 {
		t.Fatalf("rows after a restart %v", kinds(rows))
	}
}

// writeOld writes body as the old ledger file of a new data folder, moves it and opens the ledger.
func writeOld(t *testing.T, body []byte) (*testLedger, string) {
	t.Helper()
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "agent-accounts.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	tl := &testLedger{t: t, ev: &fakeEvents{}, now: t0, db: openDB(t, data), members: []string{"mbp", "mini"}, logs: &strings.Builder{}}
	if err := MoveState(context.Background(), data, tl.db); err != nil {
		t.Fatal(err)
	}
	tl.open()
	return tl, data
}

func pageJSON(t *testing.T, l *testLedger) string {
	t.Helper()
	body, err := json.Marshal(l.Page())
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestMoveStateCopiesTheOldFileOneTime(t *testing.T) {
	old, _ := twoWindows(t)
	if _, err := old.SetLevels(context.Background(), agent.AgentLimitLevels{WarnAt: 75, HighAt: 95}, human); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Ack(context.Background(), agent.AgentAccountAckRequest{}, human); err != nil {
		t.Fatal(err)
	}
	old.merge(self, loginRow(self, old.now, fiveHour(10, ptr(t0.Add(2*time.Hour)))))
	// The old file holds all of the state in one object.
	body, err := json.MarshalIndent(old.st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	tl, data := writeOld(t, body)
	want := pageJSON(t, old)
	if got := pageJSON(t, tl); got != want {
		t.Fatalf("page after the copy\n%s\nwant\n%s", got, want)
	}

	// A second start copies nothing.
	if err := os.WriteFile(filepath.Join(data, "agent-accounts.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := MoveState(context.Background(), data, tl.db); err != nil {
		t.Fatal(err)
	}
	tl.open()
	if got := pageJSON(t, tl); got != want {
		t.Fatalf("page after a second start\n%s", got)
	}

	// A machine that left stays gone after a restart.
	tl.members = []string{self}
	tl.merge(self, loginRow(self, tl.now, fiveHour(80, ptr(t0.Add(2*time.Hour)))))
	tl.open()
	if got := pageJSON(t, tl); strings.Contains(got, `"mbp"`) {
		t.Fatalf("the machine that left is back: %s", got)
	}
}

func TestLedgerWithNoOldFileOrABadOne(t *testing.T) {
	bad, data := writeOld(t, []byte("{not json"))
	for name, tl := range map[string]*testLedger{"no file": newTestLedger(t), "bad file": bad} {
		page := tl.Page()
		if page.Levels != agent.DefaultAgentLimitLevels || len(page.Acks) != 0 || page.Accounts == nil || page.Acks == nil {
			t.Fatalf("%s: page %+v", name, page)
		}
	}
	if !strings.Contains(bad.logs.String(), "not valid") {
		t.Fatalf("log %q", bad.logs.String())
	}
	// The next save replaces the bad ledger.
	bad.merge("mbp", loginRow("mbp", bad.now, fiveHour(10, ptr(t0.Add(2*time.Hour)))))
	bad.open()
	if page := bad.Page(); len(page.Accounts) != 1 {
		t.Fatalf("after a save: %+v", page)
	}
	// A file that does not read does not stop the start.
	other := filepath.Join(data, "other")
	if err := os.MkdirAll(filepath.Join(other, "agent-accounts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := MoveState(context.Background(), other, bad.db); err != nil {
		t.Fatal(err)
	}
}
