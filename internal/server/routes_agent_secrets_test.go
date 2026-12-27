package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

// secretGroup is the group of one machine as the routes, the forward and the launch use it.
type secretGroup struct {
	g               fleet.Group
	me, base, token string
}

func (f *secretGroup) Snapshot() (fleet.Group, bool) { return f.g, true }
func (f *secretGroup) Self() fleet.GroupMember       { return fleet.GroupMember{Machine: f.me} }
func (f *secretGroup) Info() (id, home string)       { return f.g.ID, f.g.Home }

func (f *secretGroup) HomeEndpoint() (string, string, bool) {
	return f.base, f.token, f.g.Home == f.me
}

func (f *secretGroup) MirrorHome() (string, string, bool) { return f.HomeEndpoint() }

func groupOf(me, home string) *secretGroup {
	return &secretGroup{g: fleet.Group{ID: "g1", Home: home}, me: me}
}

type agentRecords map[string]string

func (f agentRecords) Record(collection, id string) (json.RawMessage, bool, error) {
	r, ok := f[collection+"/"+id]
	return json.RawMessage(r), ok, nil
}

// secretRig is a real home behind its routes.
type secretRig struct {
	home   *agentsecret.Home
	store  *agentsecret.Store
	group  *secretGroup
	events *rows
	log    *bytes.Buffer
}

func noLook(string) (string, error) { return "", os.ErrNotExist }

func newSecrets(t *testing.T, g *secretGroup) *secretRig {
	t.Helper()
	dir := t.TempDir()
	st, err := agentsecret.NewStore(context.Background(), secret.NewKeychain(nil, "", agentsecret.Service, filepath.Join(dir, "v"), noLook), openCore(t, dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	agents := agentRecords{
		"agents/claude":             `{"name":"claude","runsOn":["mbp","mba"],"env":[],"updatedAt":"2026-11-02T10:00:00Z"}`,
		"agent-accounts/claude:btd": `{"id":"claude:btd","harness":"claude","provider":"anthropic","login":"oauth","secretKey":"CLAUDE_CODE_OAUTH_TOKEN","env":[{"key":"EXTRA_TOKEN","secret":true}],"updatedAt":"2026-11-02T10:00:00Z"}`,
		"agent-accounts/claude:zai": `{"id":"claude:zai","harness":"claude","provider":"zai","login":"api_key","secretKey":"ANTHROPIC_AUTH_TOKEN","baseUrl":"https://api.z.ai/api/anthropic","models":{"default":"glm-5.3"},"machines":["mbp","mba"],"env":[],"updatedAt":"2026-11-02T10:00:00Z"}`,
		"agent-accounts/codex:key":  `{"id":"codex:key","harness":"codex","provider":"openai","login":"api_key","secretKey":"OPENAI_API_KEY","env":[],"updatedAt":"2026-11-02T10:00:00Z"}`,
	}
	f := &secretRig{store: st, group: g, events: &rows{}, log: &bytes.Buffer{}}
	f.home = agentsecret.NewHome(st, g, agents, f.events, func() time.Time { return time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC) })
	f.home.Log = slog.New(slog.NewTextHandler(f.log, nil))
	return f
}

// handler routes like the server: it sets the caller and dispatches the patterns.
func (f *secretRig) handler(c server.Caller) http.Handler {
	mux := http.NewServeMux()
	for _, r := range server.AgentSecretRoutes(f.home, f.group, server.NewForward(f.group, http.DefaultClient)) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), c)))
	})
}

func (f *secretRig) do(c server.Caller, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	f.handler(c).ServeHTTP(w, r)
	return w
}

func (f *secretRig) set(t *testing.T, scope, name, key, value string) {
	t.Helper()
	if _, err := f.store.Set(context.Background(), scope, name, key, value, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *secretRig) kinds() []string {
	var out []string
	for _, r := range *f.events {
		out = append(out, r.Kind)
	}
	return out
}

// noValue checks that no event row and no log line holds the value.
func (f *secretRig) noValue(t *testing.T, value string) {
	t.Helper()
	rows, _ := json.Marshal(f.events)
	if strings.Contains(string(rows), value) {
		t.Fatalf("an event holds the value: %s", rows)
	}
	if strings.Contains(f.log.String(), value) {
		t.Fatalf("a log line holds the value: %s", f.log)
	}
}

var (
	appCaller = server.Caller{DeviceID: "d-app", Kind: string(fleet.DeviceApp), Machine: "mbp"}
	loopback  = server.Caller{Loopback: true}
	mbaD      = server.Caller{DeviceID: "d-mba", Kind: string(fleet.DeviceDaemon), Machine: "mba"}
	boxD      = server.Caller{DeviceID: "d-box", Kind: string(fleet.DeviceDaemon), Machine: "build-box"}
)

const (
	secretToken = "sk-ant-SECRET-VALUE"
	zaiKey      = "zai-SECRET-KEY-VALUE"
	tricky      = "a \"quoted\" value\nwith a new line\\ and $HOME 'and' `ticks`"
)

func TestSetListDelete(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
	w := f.do(appCaller, "PUT", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", `{"value":"`+secretToken+`"}`)
	if w.Code != 200 {
		t.Fatalf("put = %d %s", w.Code, w.Body)
	}
	// The agent * is percent-escaped by the app.
	if w := f.do(loopback, "PUT", "/v1/agent-secrets/shared/%2A/HTTPS_PROXY", `{"value":"http://p"}`); w.Code != 200 {
		t.Fatalf("put * = %d %s", w.Code, w.Body)
	}
	w = f.do(appCaller, "GET", "/v1/agent-secrets", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), secretToken) || strings.Contains(w.Body.String(), "http://p") {
		t.Fatalf("list = %d %s", w.Code, w.Body)
	}
	var l agentdef.AgentSecretList
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || len(l.Secrets) != 2 || l.Secrets[0].Agent != "*" || l.Secrets[1].Key != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("list = %+v, %v", l, err)
	}
	if w := f.do(appCaller, "DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", ""); w.Code != 204 {
		t.Fatalf("delete = %d", w.Code)
	}
	if w := f.do(appCaller, "DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", ""); w.Code != 204 {
		t.Fatalf("second delete = %d", w.Code)
	}
	if got := f.kinds(); strings.Join(got, ",") != "secret.set,secret.set,secret.set" {
		t.Fatalf("events = %v", got)
	}
	ev := (*f.events)[0]
	if ev.ID != "secret:shared/claude/ANTHROPIC_AUTH_TOKEN:1793613600000" || ev.Via != "app@mbp" || ev.ActorType != event.ActorHuman {
		t.Fatalf("event = %+v", ev)
	}
	var pl map[string]string
	_ = json.Unmarshal((*f.events)[2].Payload, &pl)
	if pl["action"] != "removed" || pl["key"] != "ANTHROPIC_AUTH_TOKEN" {
		t.Fatalf("payload = %v", pl)
	}
	f.noValue(t, secretToken)
}

func TestSetChecksThePath(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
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
	f := newSecrets(t, groupOf("mba", "mini"))
	for _, m := range []string{"GET /v1/agent-secrets", "PUT /v1/agent-secrets/shared/claude/KEY", "DELETE /v1/agent-secrets/shared/claude/KEY", "POST /v1/agent-secrets/resolve"} {
		method, path, _ := strings.Cut(m, " ")
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(`{"value":"x"}`))
		// With the mark, the forward does not send the call a second time.
		r.Header.Set(server.ForwardedHeader, "1")
		f.handler(appCaller).ServeHTTP(w, r)
		var b struct {
			Home string `json:"home"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &b)
		if w.Code != 409 || b.Home != "mini" {
			t.Errorf("%s = %d %s", m, w.Code, w.Body)
		}
	}
}

func resolveBody(machine string, refs map[string]agentdef.AgentSecretRef) string {
	b, _ := json.Marshal(agentdef.AgentSecretResolve{Order: "o1", Machine: machine, Refs: refs})
	return string(b)
}

var claudeRef = map[string]agentdef.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": {Agent: "claude", Scope: "shared"}}

func TestResolveGivesTheValuesToAMember(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", tricky)
	f.set(t, "shared", "*", "HTTPS_PROXY", "http://p")
	refs := map[string]agentdef.AgentSecretRef{"ANTHROPIC_AUTH_TOKEN": claudeRef["ANTHROPIC_AUTH_TOKEN"], "HTTPS_PROXY": {Agent: "*", Scope: "shared"}}
	w := f.do(mbaD, "POST", "/v1/agent-secrets/resolve", resolveBody("mba", refs))
	if w.Code != 200 {
		t.Fatalf("resolve = %d %s", w.Code, w.Body)
	}
	var v agentdef.AgentSecretValues
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Env["ANTHROPIC_AUTH_TOKEN"] != tricky || v.Env["HTTPS_PROXY"] != "http://p" {
		t.Fatalf("values = %+v, %v", v, err)
	}
	rows := *f.events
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
	f.noValue(t, "quoted")
	f.noValue(t, "http://p")
}

func TestResolveRefusals(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", secretToken)
	f.set(t, "build-box", "claude", "LOCAL_KEY", secretToken)
	cases := []struct {
		name   string
		caller server.Caller
		body   string
		code   int
		text   string
	}{
		{"app credential", appCaller, resolveBody("mbp", claudeRef), 403, "only a daemon"},
		{"loopback", loopback, resolveBody("mini", claudeRef), 403, "only a daemon"},
		{"loopback daemon kind", server.Caller{Loopback: true, Kind: string(fleet.DeviceDaemon), Machine: "mini"}, resolveBody("mini", claudeRef), 403, "only a daemon"},
		{"other machine", mbaD, resolveBody("mbp", claudeRef), 403, "its own machine"},
		{"not on runsOn", boxD, resolveBody("build-box", claudeRef), 403, "claude cannot run on build-box. Its Runs on list is mbp, mba."},
		{"no value", mbaD, resolveBody("mba", map[string]agentdef.AgentSecretRef{"OTHER": {Agent: "claude", Scope: "shared"}}), 404,
			"mini has no value for OTHER of claude. Type it again in Settings › Agents."},
		{"reserved key", mbaD, resolveBody("mba", map[string]agentdef.AgentSecretRef{"OVERSIRE_SESSION": {Agent: "claude", Scope: "shared"}}), 400, "valid env keys"},
	}
	for _, c := range cases {
		w := f.do(c.caller, "POST", "/v1/agent-secrets/resolve", c.body)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) || strings.Contains(w.Body.String(), secretToken) {
			t.Errorf("%s = %d %s", c.name, w.Code, w.Body)
		}
	}
	// A secret of one Mac has no Runs on check.
	local := map[string]agentdef.AgentSecretRef{"LOCAL_KEY": {Agent: "claude", Scope: "build-box"}}
	if w := f.do(boxD, "POST", "/v1/agent-secrets/resolve", resolveBody("build-box", local)); w.Code != 200 {
		t.Errorf("device scope = %d %s", w.Code, w.Body)
	}
	if n := len(*f.events); n != 1 {
		t.Errorf("events = %d, want only the good resolve", n)
	}
}

const accountKey = "/v1/agent-secrets/account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN"

func TestSetAccountSecretWritesAccountSecretSet(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
	w := f.do(appCaller, "PUT", accountKey, `{"value":"`+secretToken+`"}`)
	if w.Code != 200 || strings.Contains(w.Body.String(), secretToken) {
		t.Fatalf("put = %d %s", w.Code, w.Body)
	}
	if len(*f.events) != 1 {
		t.Fatalf("rows = %+v", *f.events)
	}
	r := (*f.events)[0]
	if r.Kind != agentdef.KindAccountSecretSet || r.ActorType != event.ActorHuman || r.Via != "app@mbp" || strings.Contains(string(r.Payload), secretToken) ||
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
	if k := f.kinds(); !slices.Equal(k, []string{"account.secret_set", "account.secret_set"}) {
		t.Fatalf("kinds = %v", k)
	}
	// The other scopes keep secret.set.
	f.do(appCaller, "PUT", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN", `{"value":"v"}`)
	if k := f.kinds(); k[2] != "secret.set" {
		t.Fatalf("kinds = %v", k)
	}
}

func TestSetAccountSecretChecksTheAccount(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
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
	if len(*f.events) != 1 {
		t.Errorf("rows = %d", len(*f.events))
	}
}

func TestSetSecretHumanOnly(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", "v")
	for _, c := range []struct{ method, path string }{
		{"PUT", accountKey}, {"PUT", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN"}, {"DELETE", "/v1/agent-secrets/shared/claude/ANTHROPIC_AUTH_TOKEN"},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"value":"x"}`))
		r.Header.Set(app.AgentHeader, "claude/s1")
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
	f := newSecrets(t, groupOf("mini", "mini"))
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
	if r := *f.events; len(r) != 1 || r[0].Via != "cli@mba" {
		t.Fatalf("rows = %+v", r)
	}
	if w := do(map[string]string{server.ForwardedHeader: "1", server.ViaHeader: "cli@mba", app.AgentHeader: "claude/s1"}); w.Code != 403 {
		t.Fatalf("forwarded agent = %d", w.Code)
	}
}

func TestResolveAccountEvent(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
	f.set(t, "account", "claude:zai", "ANTHROPIC_AUTH_TOKEN", zaiKey)
	body := `{"order":"o1","machine":"mba","account":"claude:zai","refs":{}}`
	w := f.do(mbaD, "POST", "/v1/agent-secrets/resolve", body)
	if w.Code != 200 {
		t.Fatalf("resolve = %d %s", w.Code, w.Body)
	}
	var v agentdef.AgentSecretValues
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic", "ANTHROPIC_MODEL": "glm-5.3", "ANTHROPIC_AUTH_TOKEN": zaiKey}
	if !maps.Equal(v.Env, want) {
		t.Fatalf("env keys = %v", slices.Sorted(maps.Keys(v.Env)))
	}
	var rows []event.Draft
	for _, r := range *f.events {
		if r.Kind == "secret.resolved" {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("events = %+v", *f.events)
	}
	var pl map[string]any
	_ = json.Unmarshal(rows[0].Payload, &pl)
	if pl["account"] != "claude:zai" || pl["machine"] != "mba" || pl["order"] != "o1" || fmt.Sprint(pl["keys"]) != "[ANTHROPIC_AUTH_TOKEN]" || len(pl) != 4 {
		t.Fatalf("payload = %s", rows[0].Payload)
	}
	f.noValue(t, zaiKey)
}

func TestResolveAccountRefusals(t *testing.T) {
	f := newSecrets(t, groupOf("mini", "mini"))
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
	if len(*f.events) != 0 {
		t.Errorf("events = %+v", *f.events)
	}
}

// openCore opens the core.db of the folder dir.
func openCore(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestGetAnswerUnchanged(t *testing.T) {
	dir, ctx := t.TempDir(), context.Background()
	fixture, err := os.ReadFile(filepath.Join("..", "..", "contract", "fixtures", "agent-secret-list", "keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	// An index from before the token accounts, with a value in the vault.
	if err := os.WriteFile(filepath.Join(dir, "agent-secrets.json"), fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	v := secret.NewKeychain(nil, "", agentsecret.Service, filepath.Join(dir, "v"), noLook)
	if err := v.Set(ctx, "shared/claude/ANTHROPIC_AUTH_TOKEN", "sk-ant-api-OLD-VALUE"); err != nil {
		t.Fatal(err)
	}
	db := openCore(t, dir)
	if err := agentsecret.MoveState(ctx, dir, db); err != nil {
		t.Fatal(err)
	}
	s, err := agentsecret.NewStore(ctx, v, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := groupOf("mini", "mini")
	f := &secretRig{home: agentsecret.NewHome(s, g, nil, nil, nil), store: s, group: g}
	if n, _ := f.home.Backfill(ctx); n != 1 {
		t.Fatalf("backfill = %d", n)
	}
	w := f.do(appCaller, "GET", "/v1/agent-secrets", "")
	if w.Code != 200 {
		t.Fatalf("GET = %d %s", w.Code, w.Body)
	}
	var got, want agentdef.AgentSecretList
	if err := app.Decode(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("the GET answer is not an AgentSecretList: %v: %s", err, w.Body)
	}
	if err := app.Decode(fixture, &want); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(want.Secrets, func(a, b agentdef.AgentSecretKey) int {
		return strings.Compare(a.Scope+"/"+a.Agent+"/"+a.Key, b.Scope+"/"+b.Agent+"/"+b.Key)
	})
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Fatalf("GET = %s\nwant %s", a, b)
	}
}

// noPath is a network with no path to home.
type noPath struct{}

func (noPath) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
}

var direct = peer.New(http.DefaultClient)

func launch(refs map[string]agentdef.AgentSecretRef) agentsecret.Launch {
	return agentsecret.Launch{Order: "o1", Agent: "claude", Env: map[string]string{"PLAIN": "1"}, Secrets: refs}
}

func runner(me, base string) *secretGroup {
	g := groupOf(me, "mini")
	g.base, g.token = base, "group-token"
	return g
}

func accountLaunch() agentsecret.Launch {
	return agentsecret.Launch{Order: "o1", Agent: "claude", Account: "claude:zai", Env: map[string]string{"PLAIN": "1"}}
}

func wantZaiEnv(t *testing.T, env map[string]string) {
	t.Helper()
	want := map[string]string{"PLAIN": "1", "ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic", "ANTHROPIC_MODEL": "glm-5.3", "ANTHROPIC_AUTH_TOKEN": zaiKey}
	if !maps.Equal(env, want) {
		t.Fatalf("env keys = %v", slices.Sorted(maps.Keys(env)))
	}
}

// remoteHome serves a real Home behind a server that gives the credential of caller.
func remoteHome(t *testing.T, caller server.Caller) (*secretRig, *httptest.Server) {
	t.Helper()
	f := newSecrets(t, groupOf("mini", "mini"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer group-token" {
			http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
			return
		}
		f.handler(caller).ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func TestFillOnARunnerCallsHome(t *testing.T) {
	f, srv := remoteHome(t, mbaD)
	f.set(t, "shared", "claude", "ANTHROPIC_AUTH_TOKEN", tricky)
	env, err := agentsecret.NewEnv(runner("mba", srv.URL), nil, direct).Fill(context.Background(), launch(claudeRef))
	if err != nil {
		t.Fatal(err)
	}
	if env["ANTHROPIC_AUTH_TOKEN"] != tricky || env["PLAIN"] != "1" {
		t.Fatalf("filled = %+v", env)
	}
	if len(*f.events) != 1 || (*f.events)[0].Kind != "secret.resolved" {
		t.Fatalf("events = %+v", *f.events)
	}
}

func TestFillErrors(t *testing.T) {
	_, srv := remoteHome(t, mbaD)
	_, boxSrv := remoteHome(t, boxD)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	cases := []struct {
		name string
		env  *agentsecret.Env
		want string
	}{
		{"offline", agentsecret.NewEnv(runner("mba", closed.URL), nil, direct),
			"mini (home) is offline. claude needs the secret ANTHROPIC_AUTH_TOKEN."},
		{"no route", agentsecret.NewEnv(runner("mba", srv.URL), nil, peer.New(&http.Client{Transport: noPath{}})),
			"mba cannot reach mini (home). A secret needs a route to home."},
		{"no endpoint", agentsecret.NewEnv(runner("mba", ""), nil, direct),
			"mba cannot reach mini (home). A secret needs a route to home."},
		{"no value", agentsecret.NewEnv(runner("mba", srv.URL), nil, direct),
			"mini has no value for ANTHROPIC_AUTH_TOKEN of claude. Type it again in Settings › Agents."},
		{"runs on", agentsecret.NewEnv(runner("build-box", boxSrv.URL), nil, direct),
			"claude cannot run on build-box. Its Runs on list is mbp, mba."},
	}
	for _, c := range cases {
		_, err := c.env.Fill(context.Background(), launch(claudeRef))
		var e *agentsecret.Error
		if !errors.As(err, &e) || e.Text != c.want {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

type spyTransport struct {
	bodies []string
}

func (d *spyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	d.bodies = append(d.bodies, string(b))
	r.Body = io.NopCloser(bytes.NewReader(b))
	return http.DefaultTransport.RoundTrip(r)
}

func TestFillAccountRemote(t *testing.T) {
	f, srv := remoteHome(t, mbaD)
	f.set(t, "account", "claude:zai", "ANTHROPIC_AUTH_TOKEN", zaiKey)
	spy := &spyTransport{}
	env, err := agentsecret.NewEnv(runner("mba", srv.URL), nil, peer.New(&http.Client{Transport: spy})).Fill(context.Background(), accountLaunch())
	if err != nil {
		t.Fatal(err)
	}
	wantZaiEnv(t, env)
	if len(spy.bodies) != 1 || !strings.Contains(spy.bodies[0], `"account":"claude:zai"`) || strings.Contains(spy.bodies[0], zaiKey) {
		t.Fatalf("bodies = %v", spy.bodies)
	}
}

func TestFillAccountMachineRefused(t *testing.T) {
	_, srv := remoteHome(t, boxD)
	_, err := agentsecret.NewEnv(runner("build-box", srv.URL), nil, direct).Fill(context.Background(), accountLaunch())
	var e *agentsecret.Error
	if !errors.As(err, &e) || e.Status != 403 || e.Text != "claude:zai cannot run on build-box. Its machines are mbp, mba." {
		t.Fatalf("err = %v", err)
	}
}

func TestFillAccountNoValue(t *testing.T) {
	_, srv := remoteHome(t, mbaD)
	_, err := agentsecret.NewEnv(runner("mba", srv.URL), nil, direct).Fill(context.Background(), accountLaunch())
	var e *agentsecret.Error
	want := "mini has no value for ANTHROPIC_AUTH_TOKEN of claude:zai. Set it with: oversire agent secret set ANTHROPIC_AUTH_TOKEN --account claude:zai"
	if !errors.As(err, &e) || e.Status != 404 || e.Text != want {
		t.Fatalf("err = %v", err)
	}
}
