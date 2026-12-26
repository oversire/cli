package agentsecret

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
)

type fakeGroup struct {
	g     fleet.Group
	ok    bool
	me    string
	base  string
	token string
}

func (f *fakeGroup) Snapshot() (fleet.Group, bool) { return f.g, f.ok }
func (f *fakeGroup) Self() fleet.GroupMember       { return fleet.GroupMember{Machine: f.me} }
func (f *fakeGroup) HomeEndpoint() (string, string, bool) {
	return f.base, f.token, f.g.Home == f.me
}

func groupOf(me, home string) *fakeGroup {
	return &fakeGroup{g: fleet.Group{ID: "g1", Home: home}, ok: true, me: me}
}

type fakeAgents map[string]string

func (f fakeAgents) Record(collection, id string) (json.RawMessage, bool, error) {
	r, ok := f[collection+"/"+id]
	return json.RawMessage(r), ok, nil
}

type fakeEvents struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (f *fakeEvents) Add(_ context.Context, d event.Draft) {
	f.mu.Lock()
	f.rows = append(f.rows, d)
	f.mu.Unlock()
}

type homeFixture struct {
	home   *Home
	store  *Store
	events *fakeEvents
	log    *bytes.Buffer
	index  string
}

func newHome(t *testing.T, g *fakeGroup) *homeFixture {
	t.Helper()
	dir := t.TempDir()
	index := filepath.Join(dir, "index.json")
	st, err := NewStore(secret.NewKeychain(nil, "", Service, filepath.Join(dir, "v"), noLook), index, nil)
	if err != nil {
		t.Fatal(err)
	}
	ev := &fakeEvents{}
	agents := fakeAgents{
		"agents/claude":             `{"name":"claude","runsOn":["mbp","mba"],"env":[],"updatedAt":"2026-11-02T10:00:00Z"}`,
		"agents/reviewer":           `{"name":"reviewer","cli":"claude","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`,
		"agent-accounts/claude:btd": `{"id":"claude:btd","harness":"claude","provider":"anthropic","login":"oauth","secretKey":"CLAUDE_CODE_OAUTH_TOKEN","env":[{"key":"EXTRA_TOKEN","secret":true}],"updatedAt":"2026-11-02T10:00:00Z"}`,
		"agent-accounts/claude:zai": `{"id":"claude:zai","harness":"claude","provider":"zai","login":"api_key","secretKey":"ANTHROPIC_AUTH_TOKEN","baseUrl":"https://api.z.ai/api/anthropic","models":{"default":"glm-5.3"},"machines":["mbp","mba"],"env":[],"updatedAt":"2026-11-02T10:00:00Z"}`,
		"agent-accounts/codex:key":  `{"id":"codex:key","harness":"codex","provider":"openai","login":"api_key","secretKey":"OPENAI_API_KEY","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`,
	}
	h := NewHome(st, g, agents, ev, func() time.Time { return time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC) })
	var buf bytes.Buffer
	h.Log = slog.New(slog.NewTextHandler(&buf, nil))
	return &homeFixture{home: h, store: st, events: ev, log: &buf, index: index}
}

func (f *homeFixture) set(t *testing.T, scope, agent, key, value string) {
	t.Helper()
	if _, err := f.store.Set(context.Background(), scope, agent, key, value, f.home.harnesses(scope, agent, key)); err != nil {
		t.Fatal(err)
	}
}

const token = "sk-ant-SECRET-VALUE"

var claudeRef = map[string]agent.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": {Agent: "claude", Scope: "shared"}}

// noValue checks that no event row and no log line holds the value.
func noValue(t *testing.T, f *homeFixture, value string) {
	t.Helper()
	rows, _ := json.Marshal(f.events.rows)
	if strings.Contains(string(rows), value) {
		t.Fatalf("an event holds the value: %s", rows)
	}
	if strings.Contains(f.log.String(), value) {
		t.Fatalf("a log line holds the value: %s", f.log)
	}
}

func TestForgetDropsTheSharedSecretsOfAGoneAgent(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "shared", "claude", "A", "1")
	f.set(t, "mba", "claude", "A", "2")
	f.set(t, "shared", "codex", "A", "3")
	f.home.Forget([]fleet.StoreOp{{Collection: "agents", ID: "claude", Op: fleet.StoreDelete}, {Collection: "notes", ID: "codex", Op: fleet.StoreDelete}})
	l := f.store.List()
	if len(l) != 2 || l[0].Scope != "mba" || l[1].Agent != "codex" {
		t.Fatalf("list = %+v", l)
	}
}

const oauthToken = "sk-ant-oat01-SECRET-OAUTH-VALUE"

func TestSetKeepsTheTokenAccount(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	k := agent.AgentSecretKey{Scope: "shared", Agent: "reviewer", Key: "CLAUDE_CODE_OAUTH_TOKEN"}
	if _, err := f.home.Set(context.Background(), k, agent.AgentSecretSet{Value: oauthToken}, event.Actor{}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.index)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), oauthToken) || strings.Contains(string(data), "SECRET") {
		t.Fatalf("the index holds the value: %s", data)
	}
	var idx indexFile
	if err := json.Unmarshal(data, &idx); err != nil || len(idx.Secrets) != 1 || idx.Secrets[0].Account == nil {
		t.Fatalf("index = %s, %v", data, err)
	}
	a := idx.Secrets[0].Account
	if !strings.HasPrefix(a.ID, "claude-") || a.Harness != "claude" || a.Login != agent.AgentLoginToken {
		t.Fatalf("account = %+v", a)
	}
	if want, _ := agentwire.TokenAccount(agentwire.Claude, map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": oauthToken}); a.ID != want.ID {
		t.Fatalf("id = %s, want the agent-wire id %s", a.ID, want.ID)
	}
	list, _ := json.Marshal(f.home.List())
	if strings.Contains(string(list), "account") || strings.Contains(string(list), a.ID) {
		t.Fatalf("List shows the account: %s", list)
	}
	if got := f.store.Accounts(); len(got) != 1 || got[0].ID != a.ID || got[0].Key.Agent != "reviewer" || got[0].Login != agent.AgentLoginToken {
		t.Fatalf("accounts = %+v", got)
	}
	noValue(t, f, oauthToken)
}

func TestSetNoLoginKey(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "shared", "reviewer", "FOO", "some-value")
	// A login key of another harness than the cli of the agent.
	f.set(t, "shared", "reviewer", "OPENAI_API_KEY", "sk-openai-value")
	if got := f.store.Accounts(); len(got) != 0 {
		t.Fatalf("accounts = %+v", got)
	}
	data, _ := os.ReadFile(f.index)
	if strings.Contains(string(data), "account") {
		t.Fatalf("index = %s", data)
	}
}

func TestHomeHarnessesOfAllAgents(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	for _, c := range []struct {
		agent, key string
		want       []string
	}{
		{agent.AllAgents, "ANTHROPIC_API_KEY", []string{"claude"}},
		{agent.AllAgents, "OPENAI_API_KEY", []string{"codex"}},
		{agent.AllAgents, "XAI_API_KEY", []string{"grok"}},
		{agent.AllAgents, "GITHUB_TOKEN", nil},
		{"reviewer", "CLAUDE_CODE_OAUTH_TOKEN", []string{"claude"}},
		{"reviewer", "OPENAI_API_KEY", nil},
		// A record with no cli, and no record, use the fixed order.
		{"claude", "OPENAI_API_KEY", []string{"codex"}},
		{"nobody", "ANTHROPIC_AUTH_TOKEN", []string{"claude"}},
	} {
		if got := f.home.harnesses("shared", c.agent, c.key); !slices.Equal(got, c.want) {
			t.Errorf("harnesses(%s, %s) = %v, want %v", c.agent, c.key, got, c.want)
		}
	}
}

func TestHomeOnChange(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	n := 0
	f.home.OnChange = func() { n++ }
	ctx := context.Background()
	k := agent.AgentSecretKey{Scope: "shared", Agent: "claude", Key: "ANTHROPIC_AUTH_TOKEN"}
	remove := func() {
		if err := f.home.Remove(ctx, k, event.Actor{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.home.Set(ctx, k, agent.AgentSecretSet{Value: token}, event.Actor{}); err != nil {
		t.Fatal(err)
	}
	remove()
	if n != 2 {
		t.Fatalf("OnChange after set and remove = %d", n)
	}
	// A remove of a key that is not there changes nothing.
	remove()
	f.home.Forget([]fleet.StoreOp{{Collection: "agents", ID: "claude", Op: fleet.StoreDelete}})
	if n != 2 {
		t.Fatalf("OnChange with no change = %d", n)
	}
	f.set(t, "shared", "claude", "A", "1")
	f.home.Forget([]fleet.StoreOp{{Collection: "agents", ID: "claude", Op: fleet.StoreDelete}})
	if n != 3 {
		t.Fatalf("OnChange after Forget = %d", n)
	}
}

func TestForgetAccount(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "account", "claude:btd", "CLAUDE_CODE_OAUTH_TOKEN", "v")
	f.set(t, "account", "claude:other", "CLAUDE_CODE_OAUTH_TOKEN", "v")
	f.set(t, "shared", "claude:btd", "K", "v")
	f.home.Forget([]fleet.StoreOp{{Collection: "agent-accounts", ID: "claude:btd", Op: fleet.StoreDelete}})
	got := f.store.List()
	if len(got) != 2 || got[0].Agent != "claude:other" || got[1].Scope != "shared" {
		t.Fatalf("keys = %+v", got)
	}
	// A put does not forget.
	f.home.Forget([]fleet.StoreOp{{Collection: "agent-accounts", ID: "claude:other", Op: fleet.StorePut}})
	if len(f.store.List()) != 2 {
		t.Fatal("a put dropped a secret")
	}
}

func TestHarnessesOfAccountScope(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	for _, c := range []struct {
		agent, key string
		want       []string
	}{
		{"claude:btd", "CLAUDE_CODE_OAUTH_TOKEN", []string{"claude"}},
		{"codex:key", "OPENAI_API_KEY", []string{"codex"}},
		// The record names the harness: another harness login key gives none.
		{"codex:key", "CLAUDE_CODE_OAUTH_TOKEN", nil},
		// No record: the harness before the colon.
		{"claude:gone", "ANTHROPIC_AUTH_TOKEN", []string{"claude"}},
		{"nocolon", "ANTHROPIC_AUTH_TOKEN", nil},
	} {
		if got := f.home.harnesses("account", c.agent, c.key); !slices.Equal(got, c.want) {
			t.Errorf("harnesses(account, %s, %s) = %v, want %v", c.agent, c.key, got, c.want)
		}
	}
}

const zaiKey = "zai-SECRET-KEY-VALUE"

func TestResolveAccountWithoutSecretWritesNoEvent(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.home.agents = fakeAgents{"agent-accounts/claude:mine": `{"id":"claude:mine","harness":"claude","provider":"anthropic","login":"subscription","baseUrl":"https://proxy.example.com","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`}
	v, err := f.home.Resolve(context.Background(), agent.AgentSecretResolve{Machine: "mba", Account: "claude:mine", Refs: map[string]agent.AgentSecretRef{}})
	if err != nil || v.Env["ANTHROPIC_BASE_URL"] != "https://proxy.example.com" || len(f.events.rows) != 0 {
		t.Fatalf("env = %v, err = %v, events = %+v", v.Env, err, f.events.rows)
	}
}

func TestResolveAccountWinsOverARef(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "account", "claude:zai", "ANTHROPIC_AUTH_TOKEN", zaiKey)
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", token)
	f.set(t, "shared", "claude", "OTHER", "o")
	refs := map[string]agent.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": claudeRef["ANTHROPIC_AUTH_TOKEN"], "OTHER": {Agent: "claude", Scope: "shared"}}
	v, err := f.home.Resolve(context.Background(), agent.AgentSecretResolve{Machine: "mba", Account: "claude:zai", Refs: refs})
	if err != nil || v.Env["ANTHROPIC_AUTH_TOKEN"] != zaiKey || v.Env["OTHER"] != "o" {
		t.Fatalf("keys = %v, err = %v", slices.Sorted(maps.Keys(v.Env)), err)
	}
	if !strings.Contains(f.log.String(), "ANTHROPIC_AUTH_TOKEN") || strings.Contains(f.log.String(), token) || strings.Contains(f.log.String(), zaiKey) {
		t.Fatalf("log = %s", f.log)
	}
}
