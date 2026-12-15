package agents

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

var (
	loopback = server.Caller{Loopback: true}
	mbaD     = server.Caller{DeviceID: "d-mba", Kind: string(wire.DeviceDaemon), Machine: "mba"}
)

// serve runs the routes of c for the caller, like the server does.
func serve(t *testing.T, c *Catalog, fwd Wrapper, caller server.Caller) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range c.Routes(fwd, func() string { return "mbp" }) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), caller)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func send(t *testing.T, base, method, path, body string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestAgentRoutes(t *testing.T) {
	f := newFixture(t)
	srv := serve(t, f.catalog, nil, loopback)
	if code, body := send(t, srv.URL, "PUT", "/v1/agents/glm", `{"cli":"claude","account":"claude:zai","env":[]}`); code != 200 || !strings.Contains(body, `"command":"claude -n {name}"`) {
		t.Fatalf("put = %d %s", code, body)
	}
	if code, body := send(t, srv.URL, "PUT", "/v1/agents/glm", `{"name":"other","cli":"claude"}`); code != 400 {
		t.Fatalf("name mismatch = %d %s", code, body)
	}
	if code, body := send(t, srv.URL, "PUT", "/v1/agents/glm", `{"cli":"nope"}`); code != 400 || !strings.Contains(body, "known harness") {
		t.Fatalf("invalid = %d %s", code, body)
	}
	if code, body := send(t, srv.URL, "PUT", "/v1/agents/glm", `{"cli":"claude","bogus":1}`); code != 400 {
		t.Fatalf("unknown field = %d %s", code, body)
	}
	code, body := send(t, srv.URL, "GET", "/v1/agents", "")
	var list wire.AgentList
	if err := json.Unmarshal([]byte(body), &list); code != 200 || err != nil || len(list.Agents) != 1 {
		t.Fatalf("list = %d %s", code, body)
	}
	if code, _ := send(t, srv.URL, "GET", "/v1/agents/glm", ""); code != 200 {
		t.Fatalf("get = %d", code)
	}
	if code, _ := send(t, srv.URL, "GET", "/v1/agents/none", ""); code != 404 {
		t.Fatalf("get missing = %d", code)
	}
	// The models route of a harness keeps its own pattern.
	mux := http.NewServeMux()
	for _, r := range append(f.catalog.Routes(nil, func() string { return "mbp" }), NewAPI(nil).Routes()...) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	if code, _ := send(t, srv.URL, "DELETE", "/v1/agents/glm", ""); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	if code, _ := send(t, srv.URL, "DELETE", "/v1/agents/glm", ""); code != 404 {
		t.Fatalf("delete again = %d", code)
	}
}

func TestAllAgentsEnvRoute(t *testing.T) {
	f := newFixture(t)
	srv := serve(t, f.catalog, nil, loopback)
	if code, body := send(t, srv.URL, "PUT", "/v1/agents/%2A", `{"env":[{"key":"GIT_AUTHOR_NAME","value":"Ada"},{"key":"GH_TOKEN","secret":true}]}`); code != 200 {
		t.Fatalf("put * = %d %s", code, body)
	}
	if code, body := send(t, srv.URL, "PUT", "/v1/agents/*", `{"cli":"claude","env":[]}`); code != 400 || !strings.Contains(body, "only env rows") {
		t.Fatalf("put * with a cli = %d %s", code, body)
	}
	code, body := send(t, srv.URL, "GET", "/v1/agents/*", "")
	var v wire.AgentView
	if err := json.Unmarshal([]byte(body), &v); code != 200 || err != nil || len(v.Def.Env) != 2 || v.Def.UpdatedAt.IsZero() {
		t.Fatalf("get * = %d %s", code, body)
	}
	_, body = send(t, srv.URL, "GET", "/v1/agents", "")
	if strings.Contains(body, `"name":"*"`) {
		t.Fatalf("the list has *: %s", body)
	}
	if code, _ := send(t, srv.URL, "DELETE", "/v1/agents/*", ""); code != 204 {
		t.Fatalf("delete * = %d", code)
	}
	if code, _ := send(t, srv.URL, "GET", "/v1/agents/*", ""); code != 404 {
		t.Fatalf("get * after delete = %d", code)
	}
}

func TestAgentRoutesHumanOnly(t *testing.T) {
	f := newFixture(t)
	srv := serve(t, f.catalog, nil, loopback)
	send(t, srv.URL, "PUT", "/v1/agents/a", `{"cli":"claude"}`)
	if code, body := send(t, srv.URL, "DELETE", "/v1/agents/a", "", server.AgentHeader, "claude/s1"); code != 403 {
		t.Fatalf("delete by an agent = %d %s", code, body)
	}
	if _, ok, _ := f.oplog.Record("agents", "a"); !ok {
		t.Fatal("the agent is gone")
	}
	if code, _ := send(t, srv.URL, "DELETE", "/v1/agents/a", ""); code != 204 {
		t.Fatalf("delete by a person = %d", code)
	}
}

func TestAgentPutAllFieldsByAgent(t *testing.T) {
	f := newFixture(t)
	srv := serve(t, f.catalog, nil, loopback)
	h := []string{server.AgentHeader, "claude/s1"}
	if code, body := send(t, srv.URL, "PUT", "/v1/agents/a", `{"cli":"claude","env":[]}`, h...); code != 200 {
		t.Fatalf("create = %d %s", code, body)
	}
	f.events.take(t)
	body := `{"cli":"claude","account":"claude:btd","mode":"plan","flags":["--verbose"],"model":"opus","effort":"max","runsOn":["mbp"],"command":"claude --x",
		"env":[{"key":"A","value":"1","secret":false}]}`
	if code, out := send(t, srv.URL, "PUT", "/v1/agents/a", body, h...); code != 200 {
		t.Fatalf("put = %d %s", code, out)
	}
	rows := f.events.take(t)
	var pl map[string]any
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	_ = json.Unmarshal(rows[0].Payload, &pl)
	if rows[0].ActorType != wire.ActorAgent || rows[0].Actor != "claude/s1" || rows[0].Via != "cli" ||
		strings.Join(anyStrings(pl["fields"]), ",") != "command,account,model,effort,mode,flags,runsOn,env" {
		t.Fatalf("row = %+v %s", rows[0], rows[0].Payload)
	}
}

// homeIs is the group of a member: home is mbp at base.
type homeIs struct{ base string }

func (h homeIs) MirrorHome() (string, string, bool) { return h.base, "tok", h.base == "" }
func (h homeIs) Info() (string, string)             { return "g", "mbp" }
func (h homeIs) Self() wire.GroupMember             { return wire.GroupMember{Machine: "mba"} }

func TestAgentRoutesForwardOnMember(t *testing.T) {
	f := newFixture(t)
	home := serve(t, f.catalog, nil, mbaD)
	member := serve(t, f.catalog, ci.NewForward(homeIs{base: home.URL}, &http.Client{Timeout: 5 * time.Second}), loopback)
	if code, body := send(t, member.URL, "PUT", "/v1/agents/a", `{"cli":"claude"}`); code != 200 {
		t.Fatalf("put = %d %s", code, body)
	}
	rows := f.events.take(t)
	if len(rows) != 1 || rows[0].Via != "cli@mba" || rows[0].ActorType != wire.ActorHuman {
		t.Fatalf("rows = %+v", rows)
	}
	if code, body := send(t, member.URL, "GET", "/v1/agents/a", ""); code != 200 || !strings.Contains(body, `"name":"a"`) {
		t.Fatalf("get = %d %s", code, body)
	}
	// The agent mark crosses the forward.
	send(t, member.URL, "PUT", "/v1/agents/a", `{"cli":"claude","model":"m"}`, server.AgentHeader, "claude/s9")
	if rows := f.events.take(t); len(rows) != 1 || rows[0].ActorType != wire.ActorAgent || rows[0].Actor != "claude/s9" || rows[0].Via != "cli@mba" {
		t.Fatalf("rows = %+v", rows)
	}
	if code, _ := send(t, member.URL, "DELETE", "/v1/agents/a", "", server.AgentHeader, "claude/s9"); code != 403 {
		t.Fatalf("delete by an agent = %d", code)
	}
	if code, _ := send(t, member.URL, "DELETE", "/v1/agents/a", ""); code != 204 {
		t.Fatalf("delete = %d", code)
	}
	// A daemon that does not forward cannot write.
	if code, _ := send(t, home.URL, "PUT", "/v1/agents/a", `{"cli":"claude"}`); code != 403 {
		t.Fatalf("direct daemon write = %d", code)
	}
}
