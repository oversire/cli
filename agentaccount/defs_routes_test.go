package agentaccount

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"

	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/server"
)

// serveDefs runs the user routes and the defined account routes for the caller, like the server does.
// testRoutes gives the routes with their desk.
func testRoutes(book *Book, ledger *Ledger, secrets secretReads, group Group, remote fleet.Remote, human func() string) *Routes {
	return NewRoutes(NewDesk(book, ledger, secrets, group, remote, human), ledger, group)
}

func serveDefs(t *testing.T, f *defsFixture, rt *Routes, fwd Wrapper, caller server.Caller) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range append(rt.Routes(), f.defs.Routes(fwd, func() string { return self })...) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), caller)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func doReq(t *testing.T, base, method, path, body string, header ...string) (int, string) {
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

func newRoutes(f *defsFixture) *Routes {
	return testRoutes(nil, f.ledger.Ledger, nil, routesGroup{me: self}, nil, samLee)
}

func TestDefsRoutes(t *testing.T) {
	f := newDefs(t)
	srv := serveDefs(t, f, newRoutes(f), nil, loopback)
	body := `{"id":"claude:btd","harness":"claude","provider":"anthropic","login":"oauth","secretKey":"CLAUDE_CODE_OAUTH_TOKEN","env":[]}`
	if code, out := doReq(t, srv.URL, "PUT", "/v1/agent-accounts/claude:btd", body); code != 200 || !strings.Contains(out, `"agents":[]`) {
		t.Fatalf("put = %d %s", code, out)
	}
	for name, c := range map[string]struct {
		method, path, body string
		want               int
	}{
		"get":               {"GET", "/v1/agent-accounts/claude:btd", "", 200},
		"get missing":       {"GET", "/v1/agent-accounts/claude:none", "", 404},
		"get a bad id":      {"GET", "/v1/agent-accounts/btd", "", 400},
		"id in the body":    {"PUT", "/v1/agent-accounts/claude:btd", strings.Replace(body, "claude:btd", "claude:other", 1), 400},
		"unknown field":     {"PUT", "/v1/agent-accounts/claude:btd", `{"id":"claude:btd","bogus":1}`, 400},
		"invalid":           {"PUT", "/v1/agent-accounts/claude:btd", `{"harness":"claude","provider":"anthropic","login":"oauth","env":[]}`, 400},
		"check, empty body": {"POST", "/v1/agent-accounts/claude:btd/check", "", 200},
		"check, bad body":   {"POST", "/v1/agent-accounts/claude:btd/check", `{"x":1}`, 400},
		"check missing":     {"POST", "/v1/agent-accounts/claude:none/check", "", 404},
		"the levels route":  {"PUT", "/v1/agent-accounts/levels", `{"warnAt":60,"highAt":80}`, 200},
		"the ack route":     {"POST", "/v1/agent-accounts/ack", `{}`, 200},
		"the account list":  {"GET", "/v1/agent-accounts", "", 200},
	} {
		if code, out := doReq(t, srv.URL, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s: %s %s = %d %s", name, c.method, c.path, code, out)
		}
	}
	if p := f.ledger.Page(); p.Levels.WarnAt != 60 {
		t.Errorf("the levels route did not run: %+v", p.Levels)
	}
	code, out := doReq(t, srv.URL, "GET", "/v1/agent-accounts", "")
	var page agent.AgentAccountsPage
	if err := json.Unmarshal([]byte(out), &page); code != 200 || err != nil || len(page.Defined) != 1 {
		t.Fatalf("page = %d %s", code, out)
	}
}

func TestDefsRoutesHumanOnly(t *testing.T) {
	f := newDefs(t)
	srv := serveDefs(t, f, newRoutes(f), nil, loopback)
	doReq(t, srv.URL, "PUT", "/v1/agent-accounts/claude:btd", `{"harness":"claude","provider":"anthropic","login":"subscription","env":[]}`)
	if code, out := doReq(t, srv.URL, "DELETE", "/v1/agent-accounts/claude:btd", "", server.AgentHeader, "claude/s1"); code != 403 {
		t.Fatalf("delete by an agent = %d %s", code, out)
	}
	f.putAgent("a", "claude:btd")
	if code, out := doReq(t, srv.URL, "DELETE", "/v1/agent-accounts/claude:btd", ""); code != 409 || !strings.Contains(out, "a") {
		t.Fatalf("delete in use = %d %s", code, out)
	}
	_, _ = f.oplog.Apply([]fleet.StoreOp{{Schema: fleet.StoreSchema, Collection: "agents", ID: "a", Op: fleet.StoreDelete, HLC: "000001896040000000-000000-app", Device: "app"}})
	if code, out := doReq(t, srv.URL, "DELETE", "/v1/agent-accounts/claude:btd", ""); code != 204 {
		t.Fatalf("delete = %d %s", code, out)
	}
}

func TestAccountPutAllFieldsByAgent(t *testing.T) {
	f := newDefs(t)
	srv := serveDefs(t, f, newRoutes(f), nil, loopback)
	h := []string{server.AgentHeader, "claude/s1"}
	if code, out := doReq(t, srv.URL, "PUT", "/v1/agent-accounts/claude:btd", `{"harness":"claude","provider":"anthropic","login":"subscription","env":[]}`, h...); code != 200 {
		t.Fatalf("create = %d %s", code, out)
	}
	f.ledger.rows()
	body := `{"harness":"claude","provider":"zai","login":"api_key","secretKey":"ANTHROPIC_AUTH_TOKEN","baseUrl":"https://proxy.example.com/api","label":"BTD",
		"models":{"opus":"m"},"region":"us","machines":["mini"],"env":[{"key":"A","value":"1","secret":false}]}`
	if code, out := doReq(t, srv.URL, "PUT", "/v1/agent-accounts/claude:btd", body, h...); code != 200 {
		t.Fatalf("put = %d %s", code, out)
	}
	rows := f.ledger.rows()
	if len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude/s1" {
		t.Fatalf("rows = %+v", rows)
	}
	var pl map[string]any
	_ = json.Unmarshal(rows[0].Payload, &pl)
	if got := strings.Join(strs(pl["fields"]), ","); got != "label,provider,login,secretKey,baseUrl,region,models,env,machines" {
		t.Fatalf("fields = %s", got)
	}
}

func TestDefsRoutesForwardOnMember(t *testing.T) {
	f := newDefs(t)
	home := serveDefs(t, f, newRoutes(f), nil, daemonOf("mba"))
	fwd := ci.NewForward(forwardHome{base: home.URL}, &http.Client{Timeout: 5 * time.Second})
	member := serveDefs(t, f, newRoutes(f).WithForward(fwd), fwd, loopback)
	h := []string{server.AgentHeader, "claude/s1"}
	if code, out := doReq(t, member.URL, "PUT", "/v1/agent-accounts/claude:btd", `{"harness":"claude","provider":"anthropic","login":"subscription","env":[]}`, h...); code != 200 {
		t.Fatalf("put = %d %s", code, out)
	}
	rows := f.ledger.rows()
	if len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Via != "cli@mba" {
		t.Fatalf("rows = %+v", rows)
	}
	if code, _ := doReq(t, member.URL, "DELETE", "/v1/agent-accounts/claude:btd", "", h...); code != 403 {
		t.Fatalf("delete by an agent = %d", code)
	}
	// The limits routes work on a member too.
	for _, c := range [][3]string{{"GET", "/v1/agent-accounts", ""}, {"PUT", "/v1/agent-accounts/levels", `{"warnAt":50,"highAt":80}`}, {"POST", "/v1/agent-accounts/ack", `{}`}} {
		if code, out := doReq(t, member.URL, c[0], c[1], c[2]); code != 200 {
			t.Errorf("%s %s = %d %s", c[0], c[1], code, out)
		}
	}
	if rows := f.ledger.rows(); len(rows) != 1 || rows[0].Via != "cli@mba" || rows[0].Kind != "settings.changed" {
		t.Errorf("levels rows = %+v", rows)
	}
	if code, _ := doReq(t, home.URL, "PUT", "/v1/agent-accounts/levels", `{"warnAt":50,"highAt":80}`); code != 403 {
		t.Errorf("a daemon without a forward = %d", code)
	}
}

type forwardHome struct{ base string }

func (h forwardHome) MirrorHome() (string, string, bool) { return h.base, "tok", false }
func (h forwardHome) Info() (string, string)             { return "g", "mini" }
func (h forwardHome) Self() fleet.GroupMember            { return fleet.GroupMember{Machine: "mba"} }
