package usage

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

// storeT0 is the time of the rows of the store tests.
var storeT0 = time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	return openClock(t, func() time.Time { return storeT0.Add(time.Hour) })
}

func openClock(t *testing.T, clock func() time.Time) *Store {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	file := func(name string) *store.DB {
		db, err := store.Open(ctx, filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	core := file("core.db")
	log, err := event.New(ctx, core)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewStore(ctx, core, file("telemetry.db"), log, clock)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func draft(id, kind, item string) event.Draft {
	return event.Draft{ID: id, At: storeT0, Kind: kind, Item: item, ActorType: event.ActorAgent, Actor: "claude/opus-5-5",
		Via: "hook", Summary: kind + " " + item, Payload: json.RawMessage(`{"turn":1}`)}
}

// rowKind gives the kind and the payload of a draft to event.EmitNew.
type rowKind struct {
	kind    string
	payload json.RawMessage
}

func (k rowKind) Kind() string { return k.kind }

func (k rowKind) MarshalJSON() ([]byte, error) { return json.Marshal(k.payload) }

// appendRows writes event rows to core.db, as events.Store.Append does.
func appendRows(t *testing.T, s *Store, drafts ...event.Draft) {
	t.Helper()
	err := s.core.Tx(context.Background(), func(tx *store.Tx) error {
		for _, d := range drafts {
			ctx := event.WithActor(tx.Context(), event.Actor{Type: d.ActorType, Name: d.Actor, Via: d.Via})
			subject := event.Subject{ID: d.ID, At: d.At, Item: d.Item, Parent: d.ParentItem, Summary: d.Summary}
			if _, err := event.EmitNew(tx.With(ctx), rowKind{d.Kind, d.Payload}, subject); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// setLink gives item a parent, as events.Store.SetLinks does.
func setLink(t *testing.T, s *Store, item, parent string) {
	t.Helper()
	_, moved, err := s.log.SetLinks(context.Background(), []event.Link{{Item: item, Parent: parent}})
	if err == nil {
		err = s.Relink(context.Background(), []string{item}, moved)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func urow(id string, at time.Time) TokenUsage {
	return TokenUsage{ID: id, At: at, Machine: "mbp", Harness: "claude", Model: "claude-opus-5-5", Session: "s1",
		Phase: UsageWork, Tokens: TokenCounts{Input: 10, Output: 5, CacheRead: 100, CacheWrite5m: 7, CacheWrite1h: 3, Reasoning: 2}}
}

func TestAppendUsageDropsRepeat(t *testing.T) {
	s, ctx := open(t), context.Background()
	rows, err := s.AppendUsage(ctx, []TokenUsage{urow("claude:m1", storeT0), urow("claude:m1", storeT0)})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	rows, err = s.AppendUsage(ctx, []TokenUsage{urow("claude:m1", storeT0)})
	if err != nil || len(rows) != 0 {
		t.Fatalf("a repeat is new: %+v %v", rows, err)
	}
	page, _ := s.UsageTail(ctx, 0, 0)
	if len(page.Rows) != 1 || page.Rows[0].Tokens != urow("", storeT0).Tokens || page.More {
		t.Fatalf("%+v", page)
	}
}

func TestAppendUsageQueuesOnMember(t *testing.T) {
	s, ctx := open(t), context.Background()
	queue := true
	s.QueueWhen(func() bool { return queue })
	seed(t, s, urow("claude:m1", storeT0))
	if n, _ := s.PendingUsage(ctx); n != 1 {
		t.Fatalf("pending %d", n)
	}
	queue = false
	seed(t, s, urow("claude:m2", storeT0))
	if n, _ := s.PendingUsage(ctx); n != 1 {
		t.Fatalf("pending %d", n)
	}
}

func TestUsageSumRuntime(t *testing.T) {
	s, ctx := open(t), context.Background()
	a, b, c := urow("claude:m1", storeT0), urow("claude:m2", storeT0), urow("claude:m3", storeT0)
	a.Runtime, b.Runtime = "orca", "oversire"
	if _, err := s.AppendUsage(ctx, []TokenUsage{a, b, c}); err != nil {
		t.Fatal(err)
	}
	sum, n, err := s.UsageSum(ctx, UsageSumFilter{Session: "s1", Runtime: "orca"})
	if err != nil || n != 1 || sum != a.Tokens {
		t.Fatalf("orca: %+v %d %v", sum, n, err)
	}
	if _, n, err = s.UsageSum(ctx, UsageSumFilter{Session: "s1", Subagent: "*", Runtime: "oversire"}); err != nil || n != 1 {
		t.Fatalf("oversire: %d %v", n, err)
	}
	if _, n, err = s.UsageSum(ctx, UsageSumFilter{Session: "s1"}); err != nil || n != 3 {
		t.Fatalf("all: %d %v", n, err)
	}
}

func TestAppendUsageFillsParentAndProject(t *testing.T) {
	s, ctx := open(t), context.Background()
	setLink(t, s, "OVERSIRE-859", "OVERSIRE-844")
	r := urow("claude:m1", storeT0)
	r.Item = "oversire-859"
	rows, err := s.AppendUsage(ctx, []TokenUsage{r})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	if g := rows[0]; g.Item != "OVERSIRE-859" || g.ParentItem != "OVERSIRE-844" || g.Project != "oversire" {
		t.Fatalf("%+v", g)
	}
	page, _ := s.UsageTail(context.Background(), 0, 0)
	if g := page.Rows[0]; g.Item != "OVERSIRE-859" || g.ParentItem != "OVERSIRE-844" || g.Project != "oversire" {
		t.Fatalf("stored %+v", g)
	}
	// A row with no item keeps its repo and an empty project.
	o := urow("claude:m2", storeT0)
	o.Repo = "cli"
	rows, _ = s.AppendUsage(ctx, []TokenUsage{o})
	if rows[0].Project != "" || rows[0].Repo != "cli" {
		t.Fatalf("%+v", rows[0])
	}
}

func TestNormalizeUsageRefuses(t *testing.T) {
	bad := map[string]func(*TokenUsage){
		"id":       func(r *TokenUsage) { r.ID = "nocolon" },
		"harness":  func(r *TokenUsage) { r.Harness = "" },
		"negative": func(r *TokenUsage) { r.Tokens.CacheRead = -1 },
		"no at":    func(r *TokenUsage) { r.At = time.Time{} },
	}
	for name, f := range bad {
		r := urow("claude:m1", storeT0)
		f(&r)
		if _, err := NormalizeUsage(r); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	r := urow("claude:m1", storeT0)
	r.Phase, r.SubagentTask = "", strings.Repeat("é", 300)
	g, err := NormalizeUsage(r)
	if err != nil || g.Phase != UsageOther || len([]rune(g.SubagentTask)) != 200 {
		t.Fatalf("%+v %v", g, err)
	}
}

func TestPruneClearsSubagentTask(t *testing.T) {
	s, ctx := open(t), context.Background()
	now := storeT0.Add(100 * 24 * time.Hour)
	old, fresh := urow("claude:old", now.Add(-91*24*time.Hour)), urow("claude:new", now.Add(-time.Hour))
	old.SubagentTask, fresh.SubagentTask = "find the bug", "find the bug"
	seed(t, s, old, fresh)
	if _, err := s.Prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	page, _ := s.UsageTail(ctx, 0, 0)
	if g := page.Rows[0]; g.SubagentTask != "" || g.Tokens != old.Tokens {
		t.Fatalf("%+v", g)
	}
	if g := page.Rows[1]; g.SubagentTask != "find the bug" {
		t.Fatalf("%+v", g)
	}
}

func TestUsageSumWindow(t *testing.T) {
	s, ctx := open(t), context.Background()
	sub := urow("claude:s1", storeT0.Add(time.Minute))
	sub.Subagent = "agent-1"
	other := urow("claude:o1", storeT0.Add(time.Minute))
	other.Session = "s2"
	seed(t, s, urow("claude:a", storeT0), urow("claude:b", storeT0.Add(time.Minute)), urow("claude:c", storeT0.Add(time.Hour)), sub, other)
	f := UsageSumFilter{Session: "s1", Since: storeT0.Add(time.Second), Until: storeT0.Add(time.Hour)}
	got, n, err := s.UsageSum(ctx, f)
	if err != nil || n != 1 || got.Input != 10 || got.CacheRead != 100 {
		t.Fatalf("main %+v %d %v", got, n, err)
	}
	f.Subagent = "*"
	if got, n, _ = s.UsageSum(ctx, f); n != 2 || got.Output != 10 {
		t.Fatalf("all %+v %d", got, n)
	}
	f.Subagent = "agent-1"
	if _, n, _ = s.UsageSum(ctx, f); n != 1 {
		t.Fatalf("one subagent %d", n)
	}
	if _, n, _ = s.UsageSum(ctx, UsageSumFilter{Session: "s1"}); n != 3 {
		t.Fatalf("no window %d", n)
	}
	if _, _, err = s.UsageSum(ctx, UsageSumFilter{}); err == nil {
		t.Fatal("no session")
	}
}

func TestUsageModel(t *testing.T) {
	s, ctx := open(t), context.Background()
	a, b := urow("claude:m1", storeT0), urow("claude:m2", storeT0.Add(time.Second))
	b.Model, b.Subagent = "claude-haiku-5", "a1"
	if _, err := s.AppendUsage(ctx, []TokenUsage{a, b}); err != nil {
		t.Fatal(err)
	}
	if m, err := s.UsageModel(ctx, UsageSumFilter{Session: "s1", Subagent: "a1"}); err != nil || m != "claude-haiku-5" {
		t.Fatalf("subagent model %q, %v", m, err)
	}
	if m, _ := s.UsageModel(ctx, UsageSumFilter{Session: "s1"}); m != "claude-opus-5-5" {
		t.Fatalf("main model %q", m)
	}
	if m, _ := s.UsageModel(ctx, UsageSumFilter{Session: "none", Subagent: "*"}); m != "" {
		t.Fatalf("no row gives %q", m)
	}
}

func TestAppendUsageKeepsTheTie(t *testing.T) {
	s, ctx := open(t), context.Background()
	u := urow("claude:m1", storeT0)
	u.Item, u.Tie = "OVERSIRE-859", TieTask
	if _, err := s.AppendUsage(ctx, []TokenUsage{u}); err != nil {
		t.Fatal(err)
	}
	page, err := s.UsageTail(ctx, 0, 0)
	if err != nil || len(page.Rows) != 1 || page.Rows[0].Tie != TieTask {
		t.Fatalf("%+v %v", page, err)
	}
}
