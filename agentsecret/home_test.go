package agentsecret

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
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
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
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

func (f *fakeEvents) kinds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.rows {
		out = append(out, r.Kind)
	}
	return out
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

// handler routes like the server: it sets the caller and dispatches the patterns.
func (f *homeFixture) handler(c server.Caller) http.Handler {
	mux := http.NewServeMux()
	for _, r := range f.home.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), c)))
	})
}

func (f *homeFixture) do(c server.Caller, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	f.handler(c).ServeHTTP(w, r)
	return w
}

var (
	appCaller = server.Caller{DeviceID: "d-app", Kind: string(wire.DeviceApp), Machine: "mbp"}
	loopback  = server.Caller{Loopback: true}
	mbaD      = server.Caller{DeviceID: "d-mba", Kind: string(wire.DeviceDaemon), Machine: "mba"}
	boxD      = server.Caller{DeviceID: "d-box", Kind: string(wire.DeviceDaemon), Machine: "build-box"}
)

const token = "sk-ant-SECRET-VALUE"

func TestSetListDelete(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	w := f.do(appCaller, "PUT", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", `{"value":"`+token+`"}`)
	if w.Code != 200 {
		t.Fatalf("put = %d %s", w.Code, w.Body)
	}
	// The agent * is percent-escaped by the app.
	if w := f.do(loopback, "PUT", "/v1/agent-secrets/shared/%2A/HTTPS_PROXY", `{"value":"http://p"}`); w.Code != 200 {
		t.Fatalf("put * = %d %s", w.Code, w.Body)
	}
	w = f.do(appCaller, "GET", "/v1/agent-secrets", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), "http://p") {
		t.Fatalf("list = %d %s", w.Code, w.Body)
	}
	var l agent.AgentSecretList
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || len(l.Secrets) != 2 || l.Secrets[0].Agent != "*" || l.Secrets[1].Key != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("list = %+v, %v", l, err)
	}
	if w := f.do(appCaller, "DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", ""); w.Code != 204 {
		t.Fatalf("delete = %d", w.Code)
	}
	if w := f.do(appCaller, "DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", ""); w.Code != 204 {
		t.Fatalf("second delete = %d", w.Code)
	}
	if got := f.events.kinds(); strings.Join(got, ",") != "secret.set,secret.set,secret.set" {
		t.Fatalf("events = %v", got)
	}
	ev := f.events.rows[0]
	if ev.ID != "secret:shared/claude/ANTHROPIC_AUTH_TOKEN:1793613600000" || ev.Via != "app@mbp" || ev.ActorType != event.ActorHuman {
		t.Fatalf("event = %+v", ev)
	}
	var pl map[string]string
	_ = json.Unmarshal(f.events.rows[2].Payload, &pl)
	if pl["action"] != "removed" || pl["key"] != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("payload = %v", pl)
	}
	noValue(t, f, token)
}

func TestSetChecksThePath(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	for path, want := range map[string]int{
		"/v1/agent-secrets/shared/claude/OVERSIRE_SESSION": 400,
		"/v1/agent-secrets/shared/claude/AGENT_VISOR_HOME": 400,
		"/v1/agent-secrets/shared/claude/ORCA_PANE_KEY":    400,
		"/v1/agent-secrets/shared/claude/1BAD":             400,
		"/v1/agent-secrets/shared/a%2Fb/KEY":               400,
		"/v1/agent-secrets/shared/my%20agent/KEY":          200,
	} {
		if w := f.do(appCaller, "PUT", path, `{"value":"x"}`); w.Code != want {
			t.Errorf("%s = %d %s, want %d", path, w.Code, w.Body, want)
		}
	}
	if w := f.do(appCaller, "PUT", "/v1/agent-secrets/shared/claude/KEY", `{"value":""}`); w.Code != 400 {
		t.Errorf("empty value = %d", w.Code)
	}
	if w := f.do(mbaD, "PUT", "/v1/agent-secrets/shared/claude/KEY", `{"value":"x"}`); w.Code != 403 {
		t.Errorf("daemon put = %d", w.Code)
	}
}

func TestNotHomeIs409(t *testing.T) {
	f := newHome(t, groupOf("mba", "mini"))
	for _, m := range []string{"GET /v1/agent-secrets", "PUT /v1/agent-secrets/shared/claude/KEY", "DELETE /v1/agent-secrets/shared/claude/KEY", "POST /v1/agent-secrets/resolve"} {
		method, path, _ := strings.Cut(m, " ")
		w := f.do(appCaller, method, path, `{"value":"x"}`)
		var b notHome
		_ = json.Unmarshal(w.Body.Bytes(), &b)
		if w.Code != 409 || b.Home != "mini" {
			t.Errorf("%s = %d %s", m, w.Code, w.Body)
		}
	}
}

func (f *homeFixture) set(t *testing.T, scope, agent, key, value string) {
	t.Helper()
	if _, err := f.store.Set(context.Background(), scope, agent, key, value, f.home.harnesses(scope, agent, key)); err != nil {
		t.Fatal(err)
	}
}

func resolveBody(machine string, refs map[string]agent.AgentSecretRef) string {
	b, _ := json.Marshal(agent.AgentSecretResolve{Order: "o1", Machine: machine, Refs: refs})
	return string(b)
}

var claudeRef = map[string]agent.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": {Agent: "claude", Scope: "shared"}}

func TestResolveGivesTheValuesToAMember(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", tricky)
	f.set(t, "shared", "*", "HTTPS_PROXY", "http://p")
	refs := map[string]agent.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": claudeRef["ANTHROPIC_AUTH_TOKEN"], "HTTPS_PROXY": {Agent: "*", Scope: "shared"}}
	w := f.do(mbaD, "POST", "/v1/agent-secrets/resolve", resolveBody("mba", refs))
	if w.Code != 200 {
		t.Fatalf("resolve = %d %s", w.Code, w.Body)
	}
	var v agent.AgentSecretValues
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Env["ANTHROPIC_AUTH_TOKEN"] != tricky || v.Env["HTTPS_PROXY"] != "http://p" {
		t.Fatalf("values = %+v, %v", v, err)
	}
	rows := f.events.rows
	if len(rows) != 1 || rows[0].Kind != "secret.resolved" || rows[0].ID != "secret:resolve:o1:1793613600000" {
		t.Fatalf("events = %+v", rows)
	}
	var pl struct {
		Agent   string   `json:"agent"`
		Keys    []string `json:"keys"`
		Machine string   `json:"machine"`
		Order   string   `json:"order"`
	}
	_ = json.Unmarshal(rows[0].Payload, &pl)
	if pl.Agent != "claude" || strings.Join(pl.Keys, ",") != "ANTHROPIC_AUTH_TOKEN,HTTPS_PROXY" || pl.Machine != "mba" || pl.Order != "o1" {
		t.Fatalf("payload = %+v", pl)
	}
	noValue(t, f, "quoted")
	noValue(t, f, "http://p")
}

func TestResolveRefusals(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", token)
	f.set(t, "build-box", "claude", "LOCAL_KEY", token)
	cases := []struct {
		name   string
		caller server.Caller
		body   string
		code   int
		text   string
	}{
		{"app credential", appCaller, resolveBody("mbp", claudeRef), 403, "only a daemon"},
		{"loopback", loopback, resolveBody("mini", claudeRef), 403, "only a daemon"},
		{"loopback daemon kind", server.Caller{Loopback: true, Kind: string(wire.DeviceDaemon), Machine: "mini"}, resolveBody("mini", claudeRef), 403, "only a daemon"},
		{"other machine", mbaD, resolveBody("mbp", claudeRef), 403, "its own machine"},
		{"not on runsOn", boxD, resolveBody("build-box", claudeRef), 403, "claude cannot run on build-box. Its Runs on list is mbp, mba."},
		{"no value", mbaD, resolveBody("mba", map[string]agent.AgentSecretRef{"OTHER": {Agent: "claude", Scope: "shared"}}), 404,
			"mini has no value for OTHER of claude. Type it again in Settings › Agents."},
		{"reserved key", mbaD, resolveBody("mba", map[string]agent.AgentSecretRef{"OVERSIRE_SESSION": {Agent: "claude", Scope: "shared"}}), 400, "valid env keys"},
	}
	for _, c := range cases {
		w := f.do(c.caller, "POST", "/v1/agent-secrets/resolve", c.body)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) || strings.Contains(w.Body.String(), token) {
			t.Errorf("%s = %d %s", c.name, w.Code, w.Body)
		}
	}
	// A secret of one Mac has no Runs on check.
	local := map[string]agent.AgentSecretRef{"LOCAL_KEY": {Agent: "claude", Scope: "build-box"}}
	if w := f.do(boxD, "POST", "/v1/agent-secrets/resolve", resolveBody("build-box", local)); w.Code != 200 {
		t.Errorf("device scope = %d %s", w.Code, w.Body)
	}
	if n := len(f.events.rows); n != 1 {
		t.Errorf("events = %d, want only the good resolve", n)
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

const oauthToken = "sk-ant-oat01-SECRET-OAUTH-VALUE"

func TestSetKeepsTheTokenAccount(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	if w := f.do(appCaller, "PUT", "/v1/agent-secrets/shared/reviewer/CLAUDE_CODE_OAUTH_TOKEN", `{"value":"`+oauthToken+`"}`); w.Code != 200 {
		t.Fatalf("put = %d %s", w.Code, w.Body)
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
	w := f.do(appCaller, "GET", "/v1/agent-secrets", "")
	if strings.Contains(w.Body.String(), "account") || strings.Contains(w.Body.String(), a.ID) {
		t.Fatalf("GET shows the account: %s", w.Body)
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
	f.do(appCaller, "PUT", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", `{"value":"`+token+`"}`)
	f.do(appCaller, "DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", "")
	if n != 2 {
		t.Fatalf("OnChange after set and remove = %d", n)
	}
	// A remove of a key that is not there changes nothing.
	f.do(appCaller, "DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", "")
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

const accountKey = "/v1/agent-secrets/account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN"

func TestSetAccountSecretWritesAccountSecretSet(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	w := f.do(appCaller, "PUT", accountKey, `{"value":"`+token+`"}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), token) {
		t.Fatalf("put = %d %s", w.Code, w.Body)
	}
	if len(f.events.rows) != 1 {
		t.Fatalf("rows = %+v", f.events.rows)
	}
	r := f.events.rows[0]
	if r.Kind != agent.KindAccountSecretSet || r.ActorType != event.ActorHuman || r.Via != "app@mbp" || strings.Contains(string(r.Payload), token) ||
		!strings.HasPrefix(r.ID, "secret:account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN:") {
		t.Fatalf("row = %+v %s", r, r.Payload)
	}
	var pl map[string]string
	_ = json.Unmarshal(r.Payload, &pl)
	if pl["account"] != "claude:btd" || pl["key"] != "CLAUDE_CODE_OAUTH_TOKEN" || pl["action"] != "set" || len(pl) != 3 {
		t.Fatalf("payload = %s", r.Payload)
	}
	if got := f.store.Accounts(); len(got) != 1 || got[0].Harness != "claude" {
		t.Fatalf("accounts = %+v", got)
	}
	if w := f.do(appCaller, "DELETE", accountKey, ""); w.Code != 204 {
		t.Fatalf("delete = %d %s", w.Code, w.Body)
	}
	if k := f.events.kinds(); !slices.Equal(k, []string{"account.secret_set", "account.secret_set"}) {
		t.Fatalf("kinds = %v", k)
	}
	// The other scopes keep secret.set.
	f.do(appCaller, "PUT", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", `{"value":"v"}`)
	if k := f.events.kinds(); k[2] != "secret.set" {
		t.Fatalf("kinds = %v", k)
	}
}

func TestSetAccountSecretChecksTheAccount(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	for name, path := range map[string]string{
		"no account":    "/v1/agent-secrets/account/claude:none/CLAUDE_CODE_OAUTH_TOKEN",
		"not an id":     "/v1/agent-secrets/account/claude/CLAUDE_CODE_OAUTH_TOKEN",
		"not its key":   "/v1/agent-secrets/account/claude:btd/OTHER",
		"another login": "/v1/agent-secrets/account/codex:key/CLAUDE_CODE_OAUTH_TOKEN",
	} {
		if w := f.do(appCaller, "PUT", path, `{"value":"x"}`); w.Code != 400 {
			t.Errorf("%s = %d %s", name, w.Code, w.Body)
		}
	}
	// A secret env row of the account is a secret key too.
	if w := f.do(appCaller, "PUT", "/v1/agent-secrets/account/claude:btd/EXTRA_TOKEN", `{"value":"x"}`); w.Code != 200 {
		t.Errorf("env row = %d %s", w.Code, w.Body)
	}
	if len(f.events.rows) != 1 {
		t.Errorf("rows = %d", len(f.events.rows))
	}
}

func TestSetSecretHumanOnly(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", "v")
	for _, c := range []struct{ method, path string }{
		{"PUT", accountKey}, {"PUT", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN"}, {"DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN"},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"value":"x"}`))
		r.Header.Set(server.AgentHeader, "claude/s1")
		f.handler(loopback).ServeHTTP(w, r)
		if w.Code != 403 {
			t.Errorf("%s %s = %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	if len(f.store.List()) != 1 {
		t.Fatalf("the keys changed: %+v", f.store.List())
	}
}

func TestSetSecretForwardedFromAMember(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	do := func(header map[string]string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("PUT", accountKey, strings.NewReader(`{"value":"x"}`))
		for k, v := range header {
			r.Header.Set(k, v)
		}
		f.handler(mbaD).ServeHTTP(w, r)
		return w
	}
	if w := do(nil); w.Code != 403 {
		t.Fatalf("direct daemon = %d", w.Code)
	}
	if w := do(map[string]string{server.ForwardedHeader: "1", server.ViaHeader: "cli@build-box"}); w.Code != 403 {
		t.Fatalf("via of another machine = %d", w.Code)
	}
	if w := do(map[string]string{server.ForwardedHeader: "1", server.ViaHeader: "cli@mba"}); w.Code != 200 {
		t.Fatalf("forwarded = %d %s", w.Code, w.Body)
	}
	if r := f.events.rows; len(r) != 1 || r[0].Via != "cli@mba" {
		t.Fatalf("rows = %+v", r)
	}
	if w := do(map[string]string{server.ForwardedHeader: "1", server.ViaHeader: "cli@mba", server.AgentHeader: "claude/s1"}); w.Code != 403 {
		t.Fatalf("forwarded agent = %d", w.Code)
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

func TestResolveAccountEvent(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.set(t, "account", "claude:zai", "ANTHROPIC_AUTH_TOKEN", zaiKey)
	body := `{"order":"o1","machine":"mba","account":"claude:zai","refs":{}}`
	w := f.do(mbaD, "POST", "/v1/agent-secrets/resolve", body)
	if w.Code != 200 {
		t.Fatalf("resolve = %d %s", w.Code, w.Body)
	}
	var v agent.AgentSecretValues
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic", "ANTHROPIC_MODEL": "glm-5.3", "ANTHROPIC_AUTH_TOKEN": zaiKey}
	if !maps.Equal(v.Env, want) {
		t.Fatalf("env keys = %v", slices.Sorted(maps.Keys(v.Env)))
	}
	var rows []event.Draft
	for _, r := range f.events.rows {
		if r.Kind == "secret.resolved" {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("events = %+v", f.events.rows)
	}
	var pl map[string]any
	_ = json.Unmarshal(rows[0].Payload, &pl)
	if pl["account"] != "claude:zai" || pl["machine"] != "mba" || pl["order"] != "o1" || fmt.Sprint(pl["keys"]) != "[ANTHROPIC_AUTH_TOKEN]" || len(pl) != 4 {
		t.Fatalf("payload = %s", rows[0].Payload)
	}
	noValue(t, f, zaiKey)
}

func TestResolveAccountWithoutSecretWritesNoEvent(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	f.home.agents = fakeAgents{"agent-accounts/claude:mine": `{"id":"claude:mine","harness":"claude","provider":"anthropic","login":"subscription","baseUrl":"https://proxy.example.com","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`}
	v, err := f.home.Resolve(context.Background(), agent.AgentSecretResolve{Machine: "mba", Account: "claude:mine", Refs: map[string]agent.AgentSecretRef{}})
	if err != nil || v.Env["ANTHROPIC_BASE_URL"] != "https://proxy.example.com" || len(f.events.rows) != 0 {
		t.Fatalf("env = %v, err = %v, events = %+v", v.Env, err, f.events.rows)
	}
}

func TestResolveAccountRefusals(t *testing.T) {
	f := newHome(t, groupOf("mini", "mini"))
	cases := []struct {
		name, body string
		caller     server.Caller
		code       int
		text       string
	}{
		{"machine", `{"machine":"build-box","account":"claude:zai","refs":{}}`, boxD, 403, "claude:zai cannot run on build-box. Its machines are mbp, mba."},
		{"no value", `{"machine":"mba","account":"claude:zai","refs":{}}`, mbaD, 404,
			"mini has no value for ANTHROPIC_AUTH_TOKEN of claude:zai. Set it with: oversire agent secret set ANTHROPIC_AUTH_TOKEN --account claude:zai"},
		{"no account", `{"machine":"mba","account":"claude:gone","refs":{}}`, mbaD, 404, "No account claude:gone."},
		{"bad id", `{"machine":"mba","account":"zai","refs":{}}`, mbaD, 400, "valid account"},
		{"no refs, no account", `{"machine":"mba","refs":{}}`, mbaD, 400, "valid env keys"},
	}
	for _, c := range cases {
		w := f.do(c.caller, "POST", "/v1/agent-secrets/resolve", c.body)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) {
			t.Errorf("%s = %d %s", c.name, w.Code, w.Body)
		}
	}
	if len(f.events.rows) != 0 {
		t.Errorf("events = %+v", f.events.rows)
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
