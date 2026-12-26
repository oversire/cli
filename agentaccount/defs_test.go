package agentaccount

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"

	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/store"
)

type fakeKeys []agent.AgentSecretKey

func (f fakeKeys) List() []agent.AgentSecretKey { return f }

type defsFixture struct {
	t      *testing.T
	oplog  *fleet.Records
	defs   *Defs
	ledger *testLedger
	keys   fakeKeys
	now    time.Time
}

var person = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mini"}

func newDefs(t *testing.T) *defsFixture {
	t.Helper()
	f := &defsFixture{t: t, now: t0, ledger: newTestLedger(t)}
	l, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), store.Shapes(), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f.oplog = l
	f.defs = NewDefs(l, &f.keys, f.ledger.Ledger, f.ledger.ev, func() string { return "dev-home" }, func() time.Time { return f.now })
	f.defs.WithChecks(nil, nil, func() string { return self })
	f.ledger.SetDefined(f.defs)
	return f
}

func (k *fakeKeys) set(scope, name, key string) {
	*k = append(*k, agent.AgentSecretKey{Scope: scope, Agent: name, Key: key, SetAt: t0})
}

func oauthDef(id, key string) agent.AgentAccountDef {
	return agent.AgentAccountDef{ID: id, Harness: "claude", Provider: agent.ProviderAnthropic, Login: agent.AccountLoginOAuth, SecretKey: key}
}

// putAgent writes an agent record like the app does.
func (f *defsFixture) putAgent(name, account string) {
	f.t.Helper()
	rec, _ := json.Marshal(agent.AgentDef{Name: name, CLI: "claude", Account: account, Env: []agent.AgentEnvVar{}, UpdatedAt: t0})
	res, err := f.oplog.Apply([]fleet.StoreOp{{Schema: fleet.StoreSchema, Collection: "agents", ID: name, Op: fleet.StorePut, Record: rec,
		HLC: "000001796040000000-000000-app", Device: "app"}})
	if err != nil || len(res.Accepted) != 1 {
		f.t.Fatalf("put agent: %v %+v", err, res)
	}
}

func TestDefsPutPreset(t *testing.T) {
	f := newDefs(t)
	def := agent.AgentAccountDef{ID: "claude:zai", Harness: "claude", Provider: agent.ProviderZAI, Login: agent.AccountLoginAPIKey, SecretKey: "ANTHROPIC_AUTH_TOKEN"}
	v, err := f.defs.Put(context.Background(), def, person)
	if err != nil {
		t.Fatal(err)
	}
	if v.Def.BaseURL != "https://api.z.ai/api/anthropic" || v.Def.UpdatedAt != t0 || v.Def.Env == nil {
		t.Fatalf("def = %+v", v.Def)
	}
	var row agent.AgentEnvPreview
	for _, r := range v.Env {
		if r.Key == "ANTHROPIC_BASE_URL" {
			row = r
		}
	}
	if row.Value == nil || *row.Value != v.Def.BaseURL {
		t.Fatalf("env = %+v", v.Env)
	}
	// A base URL of the user wins over the preset.
	def.ID, def.BaseURL = "claude:proxy", "https://proxy.example.com/v1"
	if v, err := f.defs.Put(context.Background(), def, person); err != nil || v.Def.BaseURL != "https://proxy.example.com/v1" {
		t.Fatalf("%+v %v", v.Def, err)
	}
}

func TestDefsPutValidates(t *testing.T) {
	f := newDefs(t)
	for _, c := range []struct {
		name string
		def  agent.AgentAccountDef
		want string
	}{
		{"id of another harness", agent.AgentAccountDef{ID: "codex:a", Harness: "claude", Provider: agent.ProviderAnthropic, Login: agent.AccountLoginSubscription}, "harness must be codex"},
		{"no colon", agent.AgentAccountDef{ID: "btd", Harness: "claude", Provider: agent.ProviderAnthropic, Login: agent.AccountLoginSubscription}, "<harness>:<name>"},
		{"unknown harness", agent.AgentAccountDef{ID: "nope:a", Harness: "nope", Provider: agent.ProviderCustom, Login: agent.AccountLoginSubscription}, "not known"},
		{"secret on a subscription", agent.AgentAccountDef{ID: "claude:a", Harness: "claude", Provider: agent.ProviderAnthropic, Login: agent.AccountLoginSubscription, SecretKey: "K"}, "no secret key"},
		{"no secret key", oauthDef("claude:a", ""), "env key of the secret"},
		{"url with a query", func() agent.AgentAccountDef {
			d := oauthDef("claude:a", "CLAUDE_CODE_OAUTH_TOKEN")
			d.BaseURL = "https://x.example.com/?k=v"
			return d
		}(), "base URL"},
		{"env row of the account", func() agent.AgentAccountDef {
			d := oauthDef("claude:a", "CLAUDE_CODE_OAUTH_TOKEN")
			d.Env = []agent.AgentEnvVar{{Key: "CLAUDE_CODE_OAUTH_TOKEN", Secret: true}}
			return d
		}(), "sets CLAUDE_CODE_OAUTH_TOKEN already"},
	} {
		_, err := f.defs.Put(context.Background(), c.def, person)
		if !app.Invalid.Of(err) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if recs, _ := f.oplog.Records("agent-accounts"); len(recs) != 0 {
		t.Errorf("records = %v", recs)
	}
}

func TestDefsPutStale(t *testing.T) {
	f := newDefs(t)
	def := oauthDef("claude:btd", "CLAUDE_CODE_OAUTH_TOKEN")
	_, _ = f.defs.Put(context.Background(), def, person)
	f.now = t0.Add(time.Hour)
	def.Label = "B"
	_, _ = f.defs.Put(context.Background(), def, person)
	def.Label, def.UpdatedAt = "C", t0
	if _, err := f.defs.Put(context.Background(), def, person); !app.Conflict.Of(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestDefsRemoveInUse(t *testing.T) {
	f := newDefs(t)
	_, _ = f.defs.Put(context.Background(), oauthDef("claude:btd", "CLAUDE_CODE_OAUTH_TOKEN"), person)
	f.putAgent("claude-btd", "claude:btd")
	f.putAgent("other", "claude:btd")
	err := f.defs.Remove(context.Background(), "claude:btd", person)
	if !app.Conflict.Of(err) || !strings.Contains(err.Error(), "claude-btd, other") {
		t.Fatalf("err = %v", err)
	}
	if _, ok, _ := f.oplog.Record("agent-accounts", "claude:btd"); !ok {
		t.Fatal("the account is gone")
	}
	if err := f.defs.Remove(context.Background(), "claude:none", person); !app.NotFound.Of(err) {
		t.Fatalf("missing: %v", err)
	}
}

type secretGroup struct{}

func (secretGroup) Snapshot() (fleet.Group, bool) { return fleet.Group{ID: "g", Home: self}, true }
func (secretGroup) Self() fleet.GroupMember       { return fleet.GroupMember{Machine: self} }

func TestDefsRemoveDropsSecrets(t *testing.T) {
	f := newDefs(t)
	dir := t.TempDir()
	vault := secret.NewKeychain(nil, "", agentsecret.Service, filepath.Join(dir, "v"), func(string) (string, error) { return "", exec.ErrNotFound })
	secrets, err := agentsecret.NewStore(vault, filepath.Join(dir, "index.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	home := agentsecret.NewHome(secrets, secretGroup{}, f.oplog, nil, nil)
	f.oplog.OnApply(func(ops []fleet.StoreOp, _ int) { home.Forget(ops) })
	ctx := context.Background()
	for _, k := range [][2]string{{"claude:btd", "CLAUDE_CODE_OAUTH_TOKEN"}, {"claude:other", "CLAUDE_CODE_OAUTH_TOKEN"}} {
		if _, err := secrets.Set(ctx, "account", k[0], k[1], "v", []string{"claude"}); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = f.defs.Put(context.Background(), oauthDef("claude:btd", "CLAUDE_CODE_OAUTH_TOKEN"), person)
	if err := f.defs.Remove(context.Background(), "claude:btd", person); err != nil {
		t.Fatal(err)
	}
	if _, ok := secrets.Value(ctx, "account", "claude:btd", "CLAUDE_CODE_OAUTH_TOKEN"); ok {
		t.Fatal("the secret of the removed account is still there")
	}
	if _, ok := secrets.Value(ctx, "account", "claude:other", "CLAUDE_CODE_OAUTH_TOKEN"); !ok {
		t.Fatal("the secret of another account is gone")
	}
}

func TestDefsEvents(t *testing.T) {
	f := newDefs(t)
	def := agent.AgentAccountDef{ID: "claude:zai", Harness: "claude", Provider: agent.ProviderZAI, Login: agent.AccountLoginAPIKey, SecretKey: "ANTHROPIC_AUTH_TOKEN",
		BaseURL: "https://api.z.ai/api/anthropic", Models: map[string]string{"opus": "glm-4.6"}}
	_, _ = f.defs.Put(context.Background(), def, person)
	f.now = t0.Add(time.Minute)
	def.BaseURL, def.Models = "https://proxy.example.com/api", map[string]string{"opus": "glm-4.7"}
	_, _ = f.defs.Put(context.Background(), def, event.Actor{Type: event.ActorAgent, Name: "claude/s1", Via: "cli@mba", Machine: "mba"})
	if _, err := f.defs.Put(context.Background(), def, person); err != nil { // no change: no row
		t.Fatal(err)
	}
	f.now = t0.Add(2 * time.Minute)
	if err := f.defs.Remove(context.Background(), "claude:zai", person); err != nil {
		t.Fatal(err)
	}
	rows := f.ledger.rows()
	if len(rows) != 3 {
		t.Fatalf("rows = %+v", rows)
	}
	pl := func(i int) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(rows[i].Payload, &m)
		return m
	}
	if rows[0].Kind != "account.changed" || pl(0)["action"] != "created" || pl(0)["fields"] != nil || pl(0)["provider"] != "zai" ||
		rows[0].ID != "account:claude:zai:"+itoa(t0.UnixMilli()) {
		t.Errorf("created = %+v %s", rows[0], rows[0].Payload)
	}
	if rows[1].ActorType != event.ActorAgent || rows[1].Actor != "claude/s1" || rows[1].Via != "cli@mba" || pl(1)["action"] != "saved" ||
		!slices.Equal(strs(pl(1)["fields"]), []string{"baseUrl", "models"}) || rows[1].Summary != "Account claude:zai saved (baseUrl, models)" {
		t.Errorf("saved = %+v %s", rows[1], rows[1].Payload)
	}
	if rows[2].Kind != "account.removed" || !strings.HasPrefix(rows[2].ID, "account:claude:zai:rm:") {
		t.Errorf("removed = %+v", rows[2])
	}
	for _, r := range rows {
		if strings.Contains(string(r.Payload)+r.Summary, "proxy.example.com") || strings.Contains(string(r.Payload)+r.Summary, "glm-4") {
			t.Errorf("a row holds a value: %+v %s", r, r.Payload)
		}
	}
}

func TestDefsImportedEvent(t *testing.T) {
	f := newDefs(t)
	def := oauthDef("claude:btd", "CLAUDE_CODE_OAUTH_TOKEN")
	def.ImportedFrom = "claude-btd"
	_, _ = f.defs.Put(context.Background(), def, person)
	f.now = t0.Add(time.Minute)
	def.BaseURL = "https://proxy.example.com/api"
	_, _ = f.defs.Put(context.Background(), def, person)
	rows := f.ledger.rows()
	if len(rows) != 2 || rows[0].Summary != "Account claude:btd imported from claude-btd" || !strings.Contains(string(rows[0].Payload), `"action":"imported"`) {
		t.Fatalf("rows = %+v", rows)
	}
	if !strings.Contains(string(rows[1].Payload), `"action":"saved"`) {
		t.Errorf("a later change of an imported account is a save: %s", rows[1].Payload)
	}
}

func strs(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		out = append(out, x.(string))
	}
	return out
}

func TestDefsListAndGet(t *testing.T) {
	f := newDefs(t)
	_, _ = f.defs.Put(context.Background(), oauthDef("claude:btd", "CLAUDE_CODE_OAUTH_TOKEN"), person)
	_, _ = f.defs.Put(context.Background(), agent.AgentAccountDef{ID: "claude:personal", Harness: "claude", Provider: agent.ProviderAnthropic, Login: agent.AccountLoginSubscription}, person)
	f.putAgent("claude-btd", "claude:btd")
	f.keys.set("account", "claude:btd", "CLAUDE_CODE_OAUTH_TOKEN")
	f.keys.set("account", "claude:personal", "X")
	f.keys.set("shared", "claude", "Y")
	list, err := f.defs.List()
	if err != nil || len(list) != 2 || list[0].Def.ID != "claude:btd" || list[1].Def.ID != "claude:personal" {
		t.Fatalf("list = %+v %v", list, err)
	}
	btd := list[0]
	if !slices.Equal(btd.Agents, []string{"claude-btd"}) || len(btd.Secrets) != 1 || btd.Secrets[0].Key != "CLAUDE_CODE_OAUTH_TOKEN" ||
		len(btd.Env) != 1 || !btd.Env[0].Secret || btd.Env[0].Value != nil || btd.Observed == nil {
		t.Fatalf("view = %+v", btd)
	}
	if v, err := f.defs.Get("claude:personal"); err != nil || v.Def.ID != "claude:personal" || len(v.Agents) != 0 {
		t.Fatalf("get = %+v %v", v, err)
	}
	if _, err := f.defs.Get("claude:none"); !app.NotFound.Of(err) {
		t.Fatalf("get missing: %v", err)
	}
}
