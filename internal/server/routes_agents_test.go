package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

// agentAccounts are the defined accounts of the agent routes.
type agentAccounts map[string]agentdef.AgentAccountDef

func (f agentAccounts) Account(id string) (agentdef.AgentAccountDef, bool, error) {
	d, ok := f[id]
	return d, ok, nil
}

// oneTurn is a runtime whose test session ends its first turn at once. It keeps the trials.
type oneTurn struct{ trials []agents.Trial }

func (o *oneTurn) Start(_ context.Context, t agents.Trial) (agents.Started, error) {
	o.trials = append(o.trials, t)
	return agents.Started{ID: "s-1", Stop: func(context.Context) error { return nil }}, nil
}

func (*oneTurn) Session(string) (agentdef.Session, bool) {
	return agentdef.Session{Turn: agentdef.TurnEnded, LastMessage: "OK", Account: "claude-zai-0001"}, true
}

func (*oneTurn) Watch() (<-chan string, func()) { return nil, func() {} }

// agentRig is a daemon with a catalog of agents.
type agentRig struct {
	records *fleet.Records
	catalog *agents.Catalog
	rows    rows
}

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()
	records, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), nil, func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = records.Close() })
	f := &agentRig{records: records}
	f.catalog = agents.NewCatalog(records, agentAccounts{
		"claude:btd": {ID: "claude:btd", Harness: "claude", Provider: agentdef.ProviderAnthropic, Login: agentdef.AccountLoginOAuth, SecretKey: "CLAUDE_CODE_OAUTH_TOKEN"},
		"claude:zai": {ID: "claude:zai", Harness: "claude", Provider: agentdef.ProviderZAI, Login: agentdef.AccountLoginAPIKey, SecretKey: "ANTHROPIC_AUTH_TOKEN"},
	}, &f.rows, func() string { return "dev-home" }, func() time.Time { return t0 })
	return f
}

// serve runs the agent routes for the caller, like the server does.
func (f *agentRig) serve(t *testing.T, fwd *server.Forward, caller server.Caller) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range server.AgentRoutes(f.catalog, fwd, func() string { return "mbp" }) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), caller)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// take gives the rows that the catalog wrote since the last call.
func (f *agentRig) take() rows {
	out := f.rows
	f.rows = nil
	return out
}

func TestAgentRoutes(t *testing.T) {
	f := newAgentRig(t)
	srv := f.serve(t, nil, loopback)
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/glm", `{"cli":"claude","account":"claude:zai","env":[]}`); code != 200 || !strings.Contains(body, `"command":"claude -n {name}"`) {
		t.Fatalf("put = %d %s", code, body)
	}
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/glm", `{"name":"other","cli":"claude"}`); code != 400 {
		t.Fatalf("name mismatch = %d %s", code, body)
	}
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/glm", `{"cli":"nope"}`); code != 400 || !strings.Contains(body, "known harness") {
		t.Fatalf("invalid = %d %s", code, body)
	}
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/glm", `{"cli":"claude","bogus":1}`); code != 400 {
		t.Fatalf("unknown field = %d %s", code, body)
	}
	code, body := doReq(t, "GET", srv.URL+"/v1/agents", "")
	var list agentdef.AgentList
	if err := json.Unmarshal([]byte(body), &list); code != 200 || err != nil || len(list.Agents) != 1 {
		t.Fatalf("list = %d %s", code, body)
	}
	if code, _ := doReq(t, "GET", srv.URL+"/v1/agents/glm", ""); code != 200 {
		t.Fatalf("get = %d", code)
	}
	if code, _ := doReq(t, "GET", srv.URL+"/v1/agents/none", ""); code != 404 {
		t.Fatalf("get missing = %d", code)
	}
	// The models route of a harness keeps its own pattern.
	mux := http.NewServeMux()
	for _, r := range append(server.AgentRoutes(f.catalog, nil, func() string { return "mbp" }), server.AgentModelRoutes(nil, nil)...) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	if code, _ := doReq(t, "DELETE", srv.URL+"/v1/agents/glm", ""); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	if code, _ := doReq(t, "DELETE", srv.URL+"/v1/agents/glm", ""); code != 404 {
		t.Fatalf("delete again = %d", code)
	}
}

func TestAllAgentsEnvRoute(t *testing.T) {
	f := newAgentRig(t)
	srv := f.serve(t, nil, loopback)
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/%2A", `{"env":[{"key":"GIT_AUTHOR_NAME","value":"Ada"},{"key":"GH_TOKEN","secret":true}]}`); code != 200 {
		t.Fatalf("put * = %d %s", code, body)
	}
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/*", `{"cli":"claude","env":[]}`); code != 400 || !strings.Contains(body, "only env rows") {
		t.Fatalf("put * with a cli = %d %s", code, body)
	}
	code, body := doReq(t, "GET", srv.URL+"/v1/agents/*", "")
	var v agentdef.AgentView
	if err := json.Unmarshal([]byte(body), &v); code != 200 || err != nil || len(v.Def.Env) != 2 || v.Def.UpdatedAt.IsZero() {
		t.Fatalf("get * = %d %s", code, body)
	}
	_, body = doReq(t, "GET", srv.URL+"/v1/agents", "")
	if strings.Contains(body, `"name":"*"`) {
		t.Fatalf("the list has *: %s", body)
	}
	if code, _ := doReq(t, "DELETE", srv.URL+"/v1/agents/*", ""); code != 204 {
		t.Fatalf("delete * = %d", code)
	}
	if code, _ := doReq(t, "GET", srv.URL+"/v1/agents/*", ""); code != 404 {
		t.Fatalf("get * after delete = %d", code)
	}
}

func TestAgentRoutesHumanOnly(t *testing.T) {
	f := newAgentRig(t)
	srv := f.serve(t, nil, loopback)
	doReq(t, "PUT", srv.URL+"/v1/agents/a", `{"cli":"claude"}`)
	if code, body := doReq(t, "DELETE", srv.URL+"/v1/agents/a", "", server.AgentHeader, "claude/s1"); code != 403 {
		t.Fatalf("delete by an agent = %d %s", code, body)
	}
	if _, ok, _ := f.records.Record("agents", "a"); !ok {
		t.Fatal("the agent is gone")
	}
	if code, _ := doReq(t, "DELETE", srv.URL+"/v1/agents/a", ""); code != 204 {
		t.Fatalf("delete by a person = %d", code)
	}
}

func TestAgentPutAllFieldsByAgent(t *testing.T) {
	f := newAgentRig(t)
	srv := f.serve(t, nil, loopback)
	h := []string{server.AgentHeader, "claude/s1"}
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/a", `{"cli":"claude","env":[]}`, h...); code != 200 {
		t.Fatalf("create = %d %s", code, body)
	}
	f.take()
	body := `{"cli":"claude","account":"claude:btd","mode":"plan","flags":["--verbose"],"model":"opus","effort":"max","runsOn":["mbp"],"command":"claude --x",
		"env":[{"key":"A","value":"1","secret":false}]}`
	if code, out := doReq(t, "PUT", srv.URL+"/v1/agents/a", body, h...); code != 200 {
		t.Fatalf("put = %d %s", code, out)
	}
	rows := f.take()
	var pl map[string]any
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	_ = json.Unmarshal(rows[0].Payload, &pl)
	if rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude/s1" || rows[0].Via != "cli" ||
		fmt.Sprint(pl["fields"]) != "[command account model effort mode flags runsOn env]" {
		t.Fatalf("row = %+v %s", rows[0], rows[0].Payload)
	}
}

func TestAgentRoutesForwardOnMember(t *testing.T) {
	f := newAgentRig(t)
	home := f.serve(t, nil, mbaD)
	member := f.serve(t, server.NewForward(forwardHome{base: home.URL}, &http.Client{Timeout: 5 * time.Second}), loopback)
	if code, body := doReq(t, "PUT", member.URL+"/v1/agents/a", `{"cli":"claude"}`); code != 200 {
		t.Fatalf("put = %d %s", code, body)
	}
	rows := f.take()
	if len(rows) != 1 || rows[0].Via != "cli@mba" || rows[0].ActorType != event.ActorHuman {
		t.Fatalf("rows = %+v", rows)
	}
	if code, body := doReq(t, "GET", member.URL+"/v1/agents/a", ""); code != 200 || !strings.Contains(body, `"name":"a"`) {
		t.Fatalf("get = %d %s", code, body)
	}
	// The agent mark crosses the forward.
	doReq(t, "PUT", member.URL+"/v1/agents/a", `{"cli":"claude","model":"m"}`, server.AgentHeader, "claude/s9")
	if rows := f.take(); len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude/s9" || rows[0].Via != "cli@mba" {
		t.Fatalf("rows = %+v", rows)
	}
	if code, _ := doReq(t, "DELETE", member.URL+"/v1/agents/a", "", server.AgentHeader, "claude/s9"); code != 403 {
		t.Fatalf("delete by an agent = %d", code)
	}
	if code, _ := doReq(t, "DELETE", member.URL+"/v1/agents/a", ""); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	// A daemon that does not forward cannot write.
	if code, _ := doReq(t, "PUT", home.URL+"/v1/agents/a", `{"cli":"claude"}`); code != 403 {
		t.Fatalf("direct daemon write = %d", code)
	}
}

func TestAgentTestOtherMachine(t *testing.T) {
	f, run := newAgentRig(t), &oneTurn{}
	f.catalog.WithTests(run, nil, nil, nil)
	srv := f.serve(t, nil, loopback)
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agents/glm", `{"cli":"claude","env":[]}`); code != 200 {
		t.Fatalf("put = %d %s", code, body)
	}
	code, body := doReq(t, "POST", srv.URL+"/v1/agents/glm/test", `{"machine":"mba"}`)
	if code != 400 || !strings.Contains(body, "Run the test on that machine") || len(run.trials) != 0 {
		t.Fatalf("other machine = %d %s", code, body)
	}
	code, body = doReq(t, "POST", srv.URL+"/v1/agents/glm/test", ``)
	if code != 200 || !strings.Contains(body, `"ok":true`) || !strings.Contains(body, `"machine":"mbp"`) {
		t.Fatalf("own machine = %d %s", code, body)
	}
	if code, _ := doReq(t, "POST", srv.URL+"/v1/agents/none/test", `{}`); code != 404 {
		t.Fatalf("missing agent = %d", code)
	}
	if code, _ := doReq(t, "POST", f.serve(t, nil, mbaD).URL+"/v1/agents/glm/test", `{}`); code != 403 {
		t.Fatalf("a daemon = %d", code)
	}
}

func TestAgentTestReadsFromHome(t *testing.T) {
	home := newAgentRig(t)
	homeURL := home.serve(t, nil, mbaD).URL
	if _, err := home.catalog.Put(t.Context(), agentdef.AgentDef{Name: "glm", CLI: "claude", Account: "claude:zai"}, event.Actor{}); err != nil {
		t.Fatal(err)
	}
	answers := func(code int, body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	const noRoute = "This daemon cannot reach home to read the agent."
	for _, c := range []struct {
		name, base, agent string
		want              string // the error; empty: the test runs
	}{
		{name: "home gives the agent", base: homeURL, agent: "glm"},
		{name: "no address", agent: "glm", want: noRoute},
		{name: "no answer", base: closed.URL, agent: "glm", want: noRoute},
		{name: "not there", base: homeURL, agent: "none", want: "No agent none."},
		{name: "refused", base: answers(500, `{"error":"disk"}`), agent: "glm", want: "Home refused to give the agent glm: 500."},
		{name: "an empty answer", base: answers(200, ""), agent: "glm", want: "Home gave an answer that is not valid."},
		{name: "a bad answer", base: answers(200, `{"def":`), agent: "glm", want: "Home gave an answer that is not valid."},
	} {
		t.Run(c.name, func(t *testing.T) {
			member, run := newAgentRig(t), &oneTurn{}
			member.catalog.WithTests(run, forwardHome{c.base}, direct, nil)
			res, err := member.catalog.Test(t.Context(), c.agent, agentdef.AgentTestRequest{}, "mba")
			if c.want != "" {
				if err == nil || err.Error() != c.want || app.NotFound.Of(err) != (c.agent == "none") || len(run.trials) != 0 {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || !res.OK || len(run.trials) != 1 || run.trials[0].Account != "claude:zai" {
				t.Fatalf("result = %+v, err = %v", res, err)
			}
		})
	}
}
