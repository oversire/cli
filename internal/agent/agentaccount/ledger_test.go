package agentaccount

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

const (
	acctID = "claude-7c1e9a40b25d3f8e3f2a"
	self   = "mini"
)

var t0 = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

type fakeEvents struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (f *fakeEvents) Add(_ context.Context, d event.Draft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, d)
}

func (f *fakeEvents) take() []event.Draft {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := f.rows
	f.rows = nil
	return rows
}

type testLedger struct {
	*Ledger
	t       *testing.T
	ev      *fakeEvents
	now     time.Time
	db      *store.DB
	members []string
	logs    *strings.Builder
}

func newTestLedger(t *testing.T) *testLedger {
	t.Helper()
	tl := &testLedger{t: t, ev: &fakeEvents{}, now: t0, db: openDB(t, t.TempDir()), members: []string{"mbp", "mini"}, logs: &strings.Builder{}}
	tl.open()
	return tl
}

func (tl *testLedger) open() {
	tl.t.Helper()
	l, err := OpenLedger(context.Background(), LedgerOptions{
		DB:      tl.db,
		Machine: func() string { return self },
		Members: func() []string { return tl.members },
		Events:  tl.ev,
		Clock:   func() time.Time { return tl.now },
		Log:     slog.New(slog.NewTextHandler(tl.logs, nil)),
	})
	if err != nil {
		tl.t.Fatal(err)
	}
	tl.Ledger = l
}

// openDB opens the core.db of the folder dir.
func openDB(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// merge sends one account of machine with the windows, read now.
func (tl *testLedger) merge(machine string, rows ...agent.AgentAccount) agent.AgentAccountsPage {
	tl.t.Helper()
	page, err := tl.Merge(context.Background(), agent.AgentAccountReport{Machine: machine, Accounts: rows, At: tl.now})
	if err != nil {
		tl.t.Fatal(err)
	}
	return page
}

// rows gives the rows that the ledger wrote since the last call. Each payload must match its schema.
func (tl *testLedger) rows() []event.Draft {
	tl.t.Helper()
	rows := tl.ev.take()
	for _, d := range rows {
		checkPayload(tl.t, d)
	}
	return rows
}

func loginRow(machine string, at time.Time, windows ...agent.AgentLimitWindow) agent.AgentAccount {
	return agent.AgentAccount{
		ID: acctID, Harness: "claude", Login: agent.AgentLoginSubscription, Plan: "max",
		Origins:  []agent.AgentAccountOrigin{{Kind: agent.OriginLogin, Machine: machine, Home: agent.OriginHomeUser}},
		Machines: []string{machine},
		Limits:   &agent.AgentLimits{Windows: windows},
		ReadAt:   at, Source: agent.AgentSourceProbe,
	}
}

func fiveHour(used float64, resetsAt *time.Time) agent.AgentLimitWindow {
	return agent.AgentLimitWindow{Key: "five_hour", Minutes: 300, UsedPercent: used, ResetsAt: resetsAt}
}

func ptr(t time.Time) *time.Time { return &t }

func kinds(rows []event.Draft) []string {
	var out []string
	for _, d := range rows {
		out = append(out, d.Kind)
	}
	return out
}

// checkPayload checks the payload of d with the properties and the required fields of its kind in the catalog.
func checkPayload(t *testing.T, d event.Draft) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string            `json:"kind"`
			ActorTypes []event.ActorType `json:"actorTypes"`
			Payload    struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"payload"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(d.Payload, &got); err != nil {
		t.Fatalf("%s: payload %s", d.Kind, d.Payload)
	}
	for _, k := range cat.Kinds {
		if k.Kind != d.Kind {
			continue
		}
		if !slices.Contains(k.ActorTypes, d.ActorType) {
			t.Errorf("%s: actor type %s", d.Kind, d.ActorType)
		}
		for name := range got {
			if _, ok := k.Payload.Properties[name]; !ok {
				t.Errorf("%s: payload field %q is not in the schema", d.Kind, name)
			}
		}
		for _, name := range k.Payload.Required {
			if _, ok := got[name]; !ok {
				t.Errorf("%s: payload has no %q", d.Kind, name)
			}
		}
		return
	}
	t.Errorf("kind %s is not in the catalog", d.Kind)
}

func TestMergeUnionsOrigins(t *testing.T) {
	tl := newTestLedger(t)
	reset := ptr(t0.Add(2 * time.Hour))
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(40, reset)))
	tl.now = t0.Add(time.Minute)
	page := tl.merge("mini", loginRow("mini", t0.Add(time.Minute), fiveHour(45, reset)))
	if len(page.Accounts) != 1 {
		t.Fatalf("%d accounts", len(page.Accounts))
	}
	a := page.Accounts[0]
	if len(a.Origins) != 2 || a.Origins[0].Machine != "mbp" || a.Origins[1].Machine != "mini" {
		t.Fatalf("origins %+v", a.Origins)
	}
	if !slices.Equal(a.Machines, []string{"mbp", "mini"}) {
		t.Fatalf("machines %v", a.Machines)
	}
	if a.Limits.Windows[0].UsedPercent != 45 || a.Plan != "max" || a.Level != agent.AgentLevelOK {
		t.Fatalf("account %+v", a)
	}
	if page.Home != self || page.Levels != agent.DefaultAgentLimitLevels {
		t.Fatalf("page %+v", page)
	}
}

func TestMergeNewestFields(t *testing.T) {
	tl := newTestLedger(t)
	old := loginRow("mbp", t0, fiveHour(40, nil))
	fresh := loginRow("mini", t0.Add(time.Minute))
	fresh.Plan, fresh.Login, fresh.Limits = "", agent.AgentLoginUnknown, nil
	fresh.Error = &agent.AgentAccountError{Code: agent.AccountErrFailed, Message: "the read failed"}
	tl.merge("mbp", old)
	a := tl.merge("mini", fresh).Accounts[0]
	if a.Plan != "max" || a.Login != agent.AgentLoginSubscription || a.Limits == nil || a.Error == nil || !a.ReadAt.Equal(fresh.ReadAt) {
		t.Fatalf("account %+v", a)
	}
}

func TestMergeReplacesTheSnapshot(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(40, nil)))
	tl.merge("mini", loginRow("mini", t0, fiveHour(40, nil)))
	a := tl.merge("mbp").Accounts[0]
	if !slices.Equal(a.Machines, []string{"mini"}) {
		t.Fatalf("machines %v", a.Machines)
	}
}

func TestMergeDropsGoneMachines(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(40, nil)))
	tl.members = []string{"mini"}
	if page := tl.merge("mini"); len(page.Accounts) != 0 {
		t.Fatalf("accounts %+v", page.Accounts)
	}

	tl.members = []string{"mbp", "mini"}
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(40, nil)))
	tl.now = t0.Add(8 * 24 * time.Hour)
	if page := tl.merge("mini"); len(page.Accounts) != 0 {
		t.Fatalf("a machine silent for 8 days: %+v", page.Accounts)
	}
}

func TestMergeKeepsSelfWithoutAGroup(t *testing.T) {
	tl := newTestLedger(t)
	tl.members = nil
	if page := tl.merge(self, loginRow(self, t0, fiveHour(40, nil))); len(page.Accounts) != 1 {
		t.Fatalf("accounts %+v", page.Accounts)
	}
}

func TestCrossingWritesOnce(t *testing.T) {
	tl := newTestLedger(t)
	reset := ptr(t0.Add(2 * time.Hour))
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(82, reset)))
	tl.now = t0.Add(5 * time.Minute)
	tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(82, reset)))
	rows := tl.rows()
	if len(rows) != 1 || rows[0].Kind != agent.KindLimitsWarned {
		t.Fatalf("rows %v", kinds(rows))
	}
	d := rows[0]
	if want := "limits:" + acctID + ":five_hour:" + itoa(reset.Unix()) + ":warn"; d.ID != want {
		t.Fatalf("id %s, want %s", d.ID, want)
	}
	if d.ActorType != event.ActorSystem || d.Actor != "agent-limits" || d.Via != "daemon" || d.Session != "" || d.Item != "" {
		t.Fatalf("row %+v", d)
	}
	if d.Summary != "Claude Max …3f2a: 5 h window at 82% (Warn)" {
		t.Fatalf("summary %q", d.Summary)
	}
}

func TestCrossingHigherLevel(t *testing.T) {
	tl := newTestLedger(t)
	reset := ptr(t0.Add(2 * time.Hour))
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(82, reset)))
	if _, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID}, Actor{Type: event.ActorHuman, Name: "Sam Lee", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	tl.now = t0.Add(10 * time.Minute)
	page := tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(93, reset)))
	rows := tl.rows()
	if got := kinds(rows); !slices.Equal(got, []string{agent.KindLimitsWarned, agent.KindLimitsAcknowledged, agent.KindLimitsWarned}) {
		t.Fatalf("rows %v", got)
	}
	if !strings.HasSuffix(rows[2].ID, ":high") {
		t.Fatalf("id %s", rows[2].ID)
	}
	if len(page.Acks) != 0 {
		t.Fatalf("the warn ack stays: %+v", page.Acks)
	}
}

func TestCrossingJumpWritesOnlyTheNewLevel(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(100, nil)))
	rows := tl.rows()
	if len(rows) != 1 || rows[0].Kind != agent.KindLimitsReached {
		t.Fatalf("rows %v", kinds(rows))
	}
}

func TestCrossingReset(t *testing.T) {
	tl := newTestLedger(t)
	old := ptr(t0.Add(2 * time.Hour))
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(93, old)))
	if _, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{}, Actor{Name: "Sam Lee", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	tl.rows()
	tl.now = t0.Add(2*time.Hour + time.Minute)
	page := tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(3, ptr(t0.Add(7*time.Hour)))))
	rows := tl.rows()
	if len(rows) != 1 || rows[0].Kind != agent.KindLimitsReset {
		t.Fatalf("rows %v", kinds(rows))
	}
	if want := "limits:" + acctID + ":five_hour:" + itoa(old.Unix()) + ":reset"; rows[0].ID != want {
		t.Fatalf("id %s", rows[0].ID)
	}
	var p resetPayload
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.From != agent.AgentLevelHigh || !p.ResetsAt.Equal(*old) {
		t.Fatalf("payload %s", rows[0].Payload)
	}
	if rows[0].Summary != "Claude Max …3f2a: 5 h window reset (was High)" {
		t.Fatalf("summary %q", rows[0].Summary)
	}
	if len(page.Acks) != 0 {
		t.Fatalf("acks %+v", page.Acks)
	}

	// The next crossing after the reset writes again.
	tl.now = tl.now.Add(time.Hour)
	tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(75, ptr(t0.Add(7*time.Hour)))))
	if rows := tl.rows(); len(rows) != 1 || rows[0].Kind != agent.KindLimitsWarned {
		t.Fatalf("rows after the reset %v", kinds(rows))
	}
}

func TestCrossingIgnoresAResetsAtJitter(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(82, ptr(t0.Add(2*time.Hour)))))
	tl.now = t0.Add(5 * time.Minute)
	tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(83, ptr(t0.Add(2*time.Hour+3*time.Second)))))
	if rows := tl.rows(); len(rows) != 1 {
		t.Fatalf("rows %v", kinds(rows))
	}
}

func TestCrossingNoResetsAt(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(91, nil)))
	rows := tl.rows()
	if len(rows) != 1 || rows[0].ID != "limits:"+acctID+":five_hour:-:high" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestCrossingRejected(t *testing.T) {
	tl := newTestLedger(t)
	row := loginRow("mbp", t0, fiveHour(40, nil), agent.AgentLimitWindow{Key: "weekly", Minutes: 10080, UsedPercent: 64})
	row.Limits.Rejected = true
	tl.merge("mbp", row)
	rows := tl.rows()
	if len(rows) != 1 || rows[0].Kind != agent.KindLimitsReached || !strings.Contains(rows[0].ID, ":weekly:-:reached") {
		t.Fatalf("rows %+v", rows)
	}
	if !strings.HasSuffix(rows[0].Summary, "weekly window at 64% (Reached), the vendor refused a call") {
		t.Fatalf("summary %q", rows[0].Summary)
	}

	// Rejected with no windows: the window ref rejected, and the time of the first refused read.
	tl2 := newTestLedger(t)
	bare := loginRow("mbp", t0)
	bare.Limits.Rejected = true
	tl2.merge("mbp", bare)
	tl2.now = t0.Add(5 * time.Minute)
	bare.ReadAt = tl2.now
	tl2.merge("mbp", bare)
	rows = tl2.rows()
	if len(rows) != 1 || rows[0].ID != "limits:"+acctID+":rejected:"+itoa(t0.Unix())+":reached" {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].Summary != "Claude Max …3f2a: the vendor refused a call (Reached)" {
		t.Fatalf("summary %q", rows[0].Summary)
	}
	res, err := tl2.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID}, Actor{Name: "Sam Lee", Via: "cli"})
	if err != nil || len(res.Acks) != 1 || res.Acks[0].Window != "rejected" {
		t.Fatalf("ack %+v %v", res, err)
	}
}

func TestFullAtOnlyAtWarn(t *testing.T) {
	tl := newTestLedger(t)
	reset := ptr(t0.Add(3 * time.Hour))
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(60, reset)))
	tl.now = t0.Add(20 * time.Minute)
	a := tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(65, reset))).Accounts[0]
	if a.Limits.Windows[0].FullAt != nil {
		t.Fatal("fullAt below Warn")
	}
	tl.now = t0.Add(40 * time.Minute)
	a = tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(80, reset))).Accounts[0]
	// 20% in 40 min: 20% more takes 40 min.
	if got := a.Limits.Windows[0].FullAt; got == nil || !got.Equal(t0.Add(80*time.Minute)) {
		t.Fatalf("fullAt %v", got)
	}
	rows := tl.rows()
	var p warnedPayload
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.FullAt == nil {
		t.Fatalf("payload %s", rows[0].Payload)
	}
}

// The ledger keeps the history of a window, so it answers the reserve time of the window.
func TestLedgerReachAt(t *testing.T) {
	tl := newTestLedger(t)
	reset := ptr(t0.Add(3 * time.Hour))
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(60, reset)))
	tl.now = t0.Add(40 * time.Minute)
	tl.merge("mbp", loginRow("mbp", tl.now, fiveHour(80, reset)))
	// 0.5% each minute: 90% is 20 min after the last sample.
	if got := tl.ReachAt(acctID, "five_hour", 90); got == nil || !got.Equal(t0.Add(60*time.Minute)) {
		t.Fatalf("reach %v", got)
	}
	if got := tl.ReachAt(acctID, "weekly", 90); got != nil {
		t.Fatalf("no history: %v", got)
	}
}

func TestSummaryHasNoEmailOrToken(t *testing.T) {
	a := agent.AgentAccount{
		ID: "claude-e2d4f6a8c0b1d3e5f7a9", Harness: "claude", Login: agent.AgentLoginToken, Plan: "pro",
		Origins: []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: "shared", Agent: "reviewer", Key: "CLAUDE_CODE_OAUTH_TOKEN"}},
	}
	got := summary(agent.KindLimitsWarned, a, fiveHour(82, nil), agent.AgentLevelWarn)
	if got != "Claude Pro shared/reviewer/CLAUDE_CODE_OAUTH_TOKEN: 5 h window at 82% (Warn)" {
		t.Fatalf("summary %q", got)
	}
	if strings.Contains(got, a.ID) || strings.Contains(got, "@") {
		t.Fatalf("summary %q has the id or an email", got)
	}
	a.Origins = append(a.Origins, agent.AgentAccountOrigin{Kind: agent.OriginLogin, Machine: "mbp", Home: "user"})
	if got := ShortAccount(a); got != "…f7a9" {
		t.Fatalf("short %q", got)
	}
	w := agent.AgentLimitWindow{Key: "weekly", Scope: "opus", UsedPercent: 91}
	if got := summary(agent.KindLimitsWarned, a, w, agent.AgentLevelHigh); !strings.Contains(got, "weekly (opus) window at 91% (High)") {
		t.Fatalf("summary %q", got)
	}
}

func TestSecretsJoinTheMerge(t *testing.T) {
	tl := newTestLedger(t)
	secret := agent.AgentAccount{
		ID: acctID, Harness: "claude", Login: agent.AgentLoginToken,
		Origins:  []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: "shared", Agent: "reviewer", Key: "CLAUDE_CODE_OAUTH_TOKEN"}},
		Machines: []string{}, ReadAt: t0, Source: agent.AgentSourceProbe,
	}
	tl.SetSecrets(context.Background(), []agent.AgentAccount{secret})
	a := tl.merge("mbp", loginRow("mbp", t0.Add(time.Minute), fiveHour(10, nil))).Accounts[0]
	if len(a.Origins) != 2 || !slices.Equal(a.Machines, []string{"mbp"}) {
		t.Fatalf("account %+v", a)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// TestPageDuringAWrite reads the page while a report waits for the writer of core.db.
func TestPageDuringAWrite(t *testing.T) {
	tl := newTestLedger(t)
	merged, read := make(chan error, 1), make(chan struct{})
	err := tl.db.Tx(t.Context(), func(*store.Tx) error {
		go func() {
			_, err := tl.Merge(context.Background(), agent.AgentAccountReport{Machine: self, Accounts: []agent.AgentAccount{{ID: "claude:a", Harness: "claude"}}, At: tl.now})
			merged <- err
		}()
		go func() {
			defer close(read)
			for len(tl.Page().Accounts) == 0 {
				time.Sleep(time.Millisecond)
			}
		}()
		select {
		case <-read:
		case <-time.After(30 * time.Second):
			t.Error("the page waits for the write")
		}
		return nil
	})
	if err := errors.Join(err, <-merged); err != nil {
		t.Fatal(err)
	}
	tl.open()
	if n := len(tl.Page().Accounts); n != 1 {
		t.Errorf("after a restart: %d accounts", n)
	}
}

func TestPageHasDefined(t *testing.T) {
	f := newDefs(t)
	v0 := f.ledger.UsageVersion()
	_, _ = f.defs.Put(context.Background(), oauthDef("claude:btd", "CLAUDE_CODE_OAUTH_TOKEN"), person)
	f.keys.set("account", "claude:btd", "CLAUDE_CODE_OAUTH_TOKEN")
	tok := agent.AgentAccount{ID: "claude-tok", Harness: "claude", Login: agent.AgentLoginToken, Machines: []string{}, ReadAt: t0, Source: agent.AgentSourceProbe,
		Origins: []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: agent.AgentSecretAccount, Agent: "claude:btd", Key: "CLAUDE_CODE_OAUTH_TOKEN"}}}
	f.ledger.SetSecrets(context.Background(), []agent.AgentAccount{tok})
	f.ledger.merge("mini", loginRow("mini", t0, fiveHour(10, nil)))
	p := f.ledger.Page()
	if len(p.Defined) != 1 || p.Defined[0].Def.ID != "claude:btd" || len(p.Defined[0].Observed) != 1 || p.Defined[0].Observed[0] != "claude-tok" || len(p.Defined[0].Secrets) != 1 {
		t.Fatalf("defined = %+v", p.Defined)
	}
	linked := map[string]string{}
	for _, a := range p.Accounts {
		linked[a.ID] = a.Defined
	}
	if len(linked) != 2 || linked["claude-tok"] != "claude:btd" || linked[acctID] != "" {
		t.Fatalf("accounts = %v", linked)
	}
	// The usage routes read the same links.
	if id, ok := f.ledger.Defined("claude-tok"); !ok || id != "claude:btd" {
		t.Fatalf("Defined = %q %v", id, ok)
	}
	if _, ok := f.ledger.Defined(acctID); ok {
		t.Fatal("a login with no defined account got a link")
	}
	if f.ledger.UsageVersion() == v0 {
		t.Error("a new link keeps the usage version")
	}
	// The page of a ledger with no source has no defined list.
	if p := newTestLedger(t).Page(); p.Defined != nil {
		t.Fatalf("defined = %+v", p.Defined)
	}
}
