package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

type fakeAccounts map[string]wire.AgentAccountDef

func (f fakeAccounts) Account(id string) (wire.AgentAccountDef, bool, error) {
	d, ok := f[id]
	return d, ok, nil
}

type fakeEvents struct {
	mu   sync.Mutex
	rows []wire.EventDraft
}

func (f *fakeEvents) Add(_ context.Context, d wire.EventDraft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, d)
}

func (f *fakeEvents) take(t *testing.T) []wire.EventDraft {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	rows := f.rows
	f.rows = nil
	for _, d := range rows {
		checkPayload(t, d)
	}
	return rows
}

// checkPayload checks the actor type and the payload of a row against event-kinds.json.
func checkPayload(t *testing.T, d wire.EventDraft) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string           `json:"kind"`
			ActorTypes []wire.ActorType `json:"actorTypes"`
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
				t.Errorf("%s: payload has %s, which the catalog does not have", d.Kind, name)
			}
		}
		for _, name := range k.Payload.Required {
			if _, ok := got[name]; !ok {
				t.Errorf("%s: payload has no %s", d.Kind, name)
			}
		}
		return
	}
	t.Errorf("%s is not in the catalog", d.Kind)
}

type fixture struct {
	oplog    *fleet.Records
	catalog  *Catalog
	events   *fakeEvents
	accounts fakeAccounts
	now      time.Time
	deleted  []string
}

var person = server.Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{events: &fakeEvents{}, now: t0, accounts: fakeAccounts{
		"claude:btd": {ID: "claude:btd", Harness: "claude", Provider: wire.ProviderAnthropic, Login: wire.AccountLoginOAuth, SecretKey: "CLAUDE_CODE_OAUTH_TOKEN", Env: []wire.AgentEnvVar{}},
		"claude:zai": {ID: "claude:zai", Harness: "claude", Provider: wire.ProviderZAI, Login: wire.AccountLoginAPIKey, SecretKey: "ANTHROPIC_AUTH_TOKEN",
			BaseURL: "https://api.z.ai/api/anthropic", Env: []wire.AgentEnvVar{}},
		"codex:key": {ID: "codex:key", Harness: "codex", Provider: wire.ProviderOpenAI, Login: wire.AccountLoginAPIKey, SecretKey: "OPENAI_API_KEY", Env: []wire.AgentEnvVar{}},
	}}
	l, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), store.Shapes(), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	l.OnApply(func(ops []wire.StoreOp, _ int) {
		for _, op := range ops {
			if op.Op == wire.StoreDelete {
				f.deleted = append(f.deleted, op.Collection+"/"+op.ID)
			}
		}
	})
	f.oplog = l
	f.catalog = NewCatalog(l, f.accounts, f.events, func() string { return "dev-home" }, func() time.Time { return f.now })
	return f
}

func TestCatalogPutValidates(t *testing.T) {
	f := newFixture(t)
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		name string
		def  wire.AgentDef
		want string
	}{
		{"empty name", wire.AgentDef{CLI: "claude"}, "agent name"},
		{"slash in the name", wire.AgentDef{Name: "a/b", CLI: "claude"}, "agent name"},
		{"star", wire.AgentDef{Name: "*", CLI: "claude"}, "all agents"},
		{"unknown harness", wire.AgentDef{Name: "x", CLI: "nope"}, "not a known harness"},
		{"unknown account", wire.AgentDef{Name: "x", CLI: "claude", Account: "claude:none"}, "does not exist"},
		{"bad account id", wire.AgentDef{Name: "x", CLI: "claude", Account: "btd"}, "not an id"},
		{"account of another harness", wire.AgentDef{Name: "x", CLI: "codex", Account: "claude:btd"}, "is for claude"},
		{"account and no cli", wire.AgentDef{Name: "x", Account: "claude:btd"}, "is for claude"},
		{"plan for codex", wire.AgentDef{Name: "x", CLI: "codex", Mode: wire.ModePlan}, "no mode plan"},
		{"flag with a semicolon", wire.AgentDef{Name: "x", CLI: "claude", Flags: []string{"--a;rm"}}, "shell operator"},
		{"env key of the account", wire.AgentDef{Name: "x", CLI: "claude", Account: "claude:btd", Env: []wire.AgentEnvVar{{Key: "CLAUDE_CODE_OAUTH_TOKEN", Secret: true}}}, "sets CLAUDE_CODE_OAUTH_TOKEN already"},
		{"env key of the base url", wire.AgentDef{Name: "x", CLI: "claude", Account: "claude:zai", Env: []wire.AgentEnvVar{{Key: "ANTHROPIC_BASE_URL", Value: str("https://x")}}}, "sets ANTHROPIC_BASE_URL already"},
		{"reserved env key", wire.AgentDef{Name: "x", CLI: "claude", Env: []wire.AgentEnvVar{{Key: "OVERSIRE_X", Value: str("1")}}}, "reserved"},
		{"env with no value", wire.AgentDef{Name: "x", CLI: "claude", Env: []wire.AgentEnvVar{{Key: "A"}}}, "Type a value"},
	} {
		_, err := f.catalog.Put(context.Background(), c.def, person)
		if !app.Invalid.Of(err) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if got := f.events.take(t); len(got) != 0 {
		t.Errorf("rows = %+v", got)
	}
	if recs, _ := f.oplog.Records("agents"); len(recs) != 0 {
		t.Errorf("records = %v", recs)
	}
}

func TestCatalogPutWritesStoreOp(t *testing.T) {
	f := newFixture(t)
	v, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "glm", CLI: "claude", Account: "claude:zai", Model: "glm-4.6", Mode: wire.ModeSkip}, person)
	if err != nil {
		t.Fatal(err)
	}
	if v.Command != "claude -n {name} --dangerously-skip-permissions" || v.AccountLabel != "Claude · Zai" || v.Def.UpdatedAt != t0 || len(v.UsedBy) != 0 {
		t.Fatalf("view = %+v", v)
	}
	rec, ok, _ := f.oplog.Record("agents", "glm")
	if !ok {
		t.Fatal("no record")
	}
	var got wire.AgentDef
	if err := json.Unmarshal(rec, &got); err != nil || got.Account != "claude:zai" || got.Env == nil {
		t.Fatalf("record = %s %v", rec, err)
	}
	pull, _ := f.oplog.Pull(0, 10)
	if len(pull.Ops) != 1 || pull.Ops[0].Device != "dev-home" || pull.Ops[0].Schema != wire.StoreSchema {
		t.Fatalf("ops = %+v", pull.Ops)
	}
	rows := f.events.take(t)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	var pl map[string]any
	_ = json.Unmarshal(r.Payload, &pl)
	if r.Kind != "agent.changed" || r.ActorType != wire.ActorHuman || r.Via != "cli" || r.ID != "daemon:agent:glm:"+itoa(t0.UnixMilli()) ||
		pl["action"] != "created" || pl["account"] != "claude:zai" || !slices.Equal(anyStrings(pl["fields"]), []string{"cli", "account", "model", "mode"}) {
		t.Fatalf("row = %+v %s", r, r.Payload)
	}

	// A save names the fields that changed. A save that changes nothing writes nothing.
	f.now = t0.Add(time.Minute)
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "glm", CLI: "claude", Account: "claude:zai", Model: "glm-4.7", Mode: wire.ModeSkip}, person); err != nil {
		t.Fatal(err)
	}
	rows = f.events.take(t)
	_ = json.Unmarshal(rows[0].Payload, &pl)
	if len(rows) != 1 || pl["action"] != "saved" || !slices.Equal(anyStrings(pl["fields"]), []string{"model"}) {
		t.Fatalf("rows = %+v %s", rows, rows[0].Payload)
	}
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "glm", CLI: "claude", Account: "claude:zai", Model: "glm-4.7", Mode: wire.ModeSkip}, person); err != nil {
		t.Fatal(err)
	}
	if rows := f.events.take(t); len(rows) != 0 {
		t.Fatalf("a no-op wrote %+v", rows)
	}
	if pull, _ := f.oplog.Pull(0, 10); len(pull.Ops) != 1 {
		t.Fatalf("the log has %d records", len(pull.Ops))
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func anyStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestCatalogPutStale(t *testing.T) {
	f := newFixture(t)
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "a", CLI: "claude"}, person); err != nil {
		t.Fatal(err)
	}
	f.now = t0.Add(time.Hour)
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "a", CLI: "claude", Model: "x"}, person); err != nil {
		t.Fatal(err)
	}
	_, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "a", CLI: "claude", Model: "y", UpdatedAt: t0}, person)
	if !app.Conflict.Of(err) {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "a", CLI: "claude", Model: "y", UpdatedAt: t0.Add(time.Hour)}, person); err != nil {
		t.Fatalf("a current stamp: %v", err)
	}
}

func TestCatalogRemove(t *testing.T) {
	f := newFixture(t)
	if err := f.catalog.Remove(context.Background(), "a", person); !app.NotFound.Of(err) {
		t.Fatalf("missing: %v", err)
	}
	f.catalog.Put(context.Background(), wire.AgentDef{Name: "a", CLI: "claude"}, person)
	f.events.take(t)
	f.now = t0.Add(time.Minute)
	if err := f.catalog.Remove(context.Background(), "a", person); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := f.oplog.Record("agents", "a"); ok {
		t.Fatal("the record is still there")
	}
	if !slices.Equal(f.deleted, []string{"agents/a"}) {
		t.Fatalf("deleted = %v (the secrets go with OnApply)", f.deleted)
	}
	rows := f.events.take(t)
	if len(rows) != 1 || rows[0].Kind != "agent.removed" || !strings.Contains(rows[0].ID, ":rm:") {
		t.Fatalf("rows = %+v", rows)
	}
	// The same name can come back after the tombstone.
	if _, err := f.catalog.Put(context.Background(), wire.AgentDef{Name: "a", CLI: "claude"}, person); err != nil {
		t.Fatalf("put after remove: %v", err)
	}
	if _, ok, _ := f.oplog.Record("agents", "a"); !ok {
		t.Fatal("the new record lost")
	}
}

type fakeSessions []agent.Session

func (f fakeSessions) All() []agent.Session { return f }

func TestCatalogListAndGet(t *testing.T) {
	f := newFixture(t)
	f.catalog.WithSessions(fakeSessions{{ID: "s1", Key: "OVERSIRE-1", Profile: "b"}, {ID: "s2", Profile: "b"}, {ID: "s3", Profile: "other"}})
	f.catalog.Put(context.Background(), wire.AgentDef{Name: "b", CLI: "claude"}, person)
	f.catalog.Put(context.Background(), wire.AgentDef{Name: "a", CLI: "codex", Mode: wire.ModeSkip}, person)
	// The env record of all agents is not an agent.
	f.oplog.Apply([]wire.StoreOp{{Schema: wire.StoreSchema, Collection: "agents", ID: "*", Op: wire.StorePut, HLC: "000000000000001-000000-x", Device: "x",
		Record: json.RawMessage(`{"name":"*","env":[],"updatedAt":"2026-12-14T12:00:00Z"}`)}})
	list, err := f.catalog.List()
	if err != nil || len(list) != 2 || list[0].Def.Name != "a" || list[1].Def.Name != "b" {
		t.Fatalf("list = %+v %v", list, err)
	}
	if !slices.Equal(list[1].UsedBy, []string{"OVERSIRE-1", "s2"}) || list[0].UsedBy == nil || list[0].Command != "codex --dangerously-bypass-approvals-and-sandbox" {
		t.Fatalf("list = %+v", list)
	}
	if _, err := f.catalog.Get("zz"); !app.NotFound.Of(err) {
		t.Fatalf("get: %v", err)
	}
	// The app reads the env of all agents by its name.
	if v, err := f.catalog.Get("*"); err != nil || v.Def.Name != "*" {
		t.Fatalf("get * = %+v %v", v, err)
	}
}
