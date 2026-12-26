package agentaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"

	"github.com/oversire/cli/server"
)

// routesGroup is a Group with a fixed roster. bases gives the URL of each member.
type routesGroup struct {
	g     *fleet.Group
	me    string
	bases map[string]string
}

func (f routesGroup) Snapshot() (fleet.Group, bool) {
	if f.g == nil {
		return fleet.Group{}, false
	}
	return *f.g, true
}

func (f routesGroup) Self() fleet.GroupMember { return fleet.GroupMember{Machine: f.me} }

func (f routesGroup) MemberEndpoint(machine string) (string, string, bool) {
	b, ok := f.bases[machine]
	return b, "tok", ok
}

func roster(home, me string, machines ...string) routesGroup {
	g := &fleet.Group{Home: home}
	for _, m := range machines {
		g.Members = append(g.Members, fleet.GroupMember{Machine: m})
	}
	return routesGroup{g: g, me: me, bases: map[string]string{}}
}

// fakeSecretReads counts the reads and gives fixed rows.
type fakeSecretReads struct {
	reads atomic.Int32
	rows  []agent.AgentAccount
}

func (f *fakeSecretReads) ReadNow(context.Context)    { f.reads.Add(1) }
func (f *fakeSecretReads) Rows() []agent.AgentAccount { return f.rows }

var (
	loopback = server.Caller{Loopback: true}
	appMBP   = server.Caller{DeviceID: "d-app", Kind: string(fleet.DeviceApp), Machine: "mbp"}
	daemonOf = func(m string) server.Caller {
		return server.Caller{DeviceID: "d-" + m, Kind: string(fleet.DeviceDaemon), Machine: m}
	}
)

// call sends one request to the routes as caller c.
func call(rt *Routes, c server.Caller, method, path string, body []byte) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, r := range rt.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req = req.WithContext(server.WithCaller(req.Context(), c))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func reportBody(t *testing.T, machine string, rows ...agent.AgentAccount) []byte {
	t.Helper()
	b, err := json.Marshal(agent.AgentAccountReport{Machine: machine, Accounts: rows, At: t0})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func idRow(id, machine string, used float64) agent.AgentAccount {
	r := loginRow(machine, t0, fiveHour(used, nil))
	r.ID = id
	return r
}

func TestReportNeedsADaemonCredential(t *testing.T) {
	tl := newTestLedger(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, nil)
	cases := []struct {
		name   string
		caller server.Caller
		body   string
		code   int
		text   string
	}{
		{"loopback", loopback, "mbp", 403, "only a daemon of the group reports agent accounts"},
		{"app", appMBP, "mbp", 403, "only a daemon of the group reports agent accounts"},
		{"other machine", daemonOf("mbp"), "mini", 403, "its own machine"},
		{"own machine", daemonOf("mbp"), "mbp", 200, `"accounts"`},
	}
	for _, c := range cases {
		w := call(rt, c.caller, "POST", "/v1/agent-accounts/report", reportBody(t, c.body, loginRow(c.body, t0, fiveHour(20, nil))))
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) {
			t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	var page agent.AgentAccountsPage
	w := call(rt, daemonOf("mbp"), "POST", "/v1/agent-accounts/report", reportBody(t, "mbp", loginRow("mbp", t0, fiveHour(20, nil))))
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Accounts) != 1 || page.Accounts[0].Machines[0] != "mbp" {
		t.Fatalf("page %s %v", w.Body, err)
	}
}

func TestReportOnAMember(t *testing.T) {
	tl := newTestLedger(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mbp", "mini", "mbp"), nil, nil, nil)
	w := call(rt, daemonOf("mba"), "POST", "/v1/agent-accounts/report", reportBody(t, "mba"))
	if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != `{"error":"mini is home","home":"mini"}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestReportWithoutAGroupOrWithACloud(t *testing.T) {
	cloud := roster("mini", "mbp", "mini", "mbp")
	cloud.g.Cloud = &fleet.GroupCloud{}
	for name, g := range map[string]routesGroup{"no group": {me: "mbp"}, "cloud": cloud} {
		tl := newTestLedger(t)
		rt := NewRoutes(nil, tl.Ledger, nil, g, nil, nil, nil)
		w := call(rt, daemonOf("mbp"), "POST", "/v1/agent-accounts/report", reportBody(t, "mbp", loginRow("mbp", t0)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestReportLimits(t *testing.T) {
	tl := newTestLedger(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, nil)
	many := make([]agent.AgentAccount, maxReport+1)
	for i := range many {
		many[i] = idRow(fmt.Sprintf("claude-%03d", i), "mbp", 1)
	}
	noOrigin := loginRow("mbp", t0)
	noOrigin.Origins = nil
	huge := append(reportBody(t, "mbp"), bytes.Repeat([]byte(" "), 2<<20)...)
	cases := []struct {
		name string
		body []byte
		code int
	}{
		{"101 accounts", reportBody(t, "mbp", many...), 400},
		{"bad id", reportBody(t, "mbp", idRow("claude/../x", "mbp", 1)), 400},
		{"empty id", reportBody(t, "mbp", idRow("", "mbp", 1)), 400},
		{"no origin", reportBody(t, "mbp", noOrigin), 400},
		{"2 MiB", huge, 413},
		{"100 accounts", reportBody(t, "mbp", many[:maxReport]...), 200},
	}
	for _, c := range cases {
		if w := call(rt, daemonOf("mbp"), "POST", "/v1/agent-accounts/report", c.body); w.Code != c.code {
			t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
}

func TestReadOnlyForHome(t *testing.T) {
	tb := newTestBook(t, oneClaude(account(claudeID, 10, time.Time{})), nil)
	rt := NewRoutes(tb.Book, nil, nil, roster("mini", "mbp", "mini", "mbp", "mba"), nil, nil, nil)
	for name, c := range map[string]server.Caller{"mba": daemonOf("mba"), "loopback": loopback, "app": appMBP} {
		if w := call(rt, c, "POST", "/v1/agent-accounts/read", nil); w.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if c := tb.logins.takeCalls(); len(c) != 0 {
		t.Fatalf("reads before home asks: %v", c)
	}
	w := call(rt, daemonOf("mini"), "POST", "/v1/agent-accounts/read", nil)
	var rep agent.AgentAccountReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); w.Code != 200 || err != nil || rep.Machine != "mbp" || len(rep.Accounts) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if c := tb.logins.takeCalls(); len(c) != 1 {
		t.Fatalf("reads %v", c)
	}
}

// memberServer answers the read route with the report of machine.
func memberServer(t *testing.T, rep agent.AgentAccountReport) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/agent-accounts/read" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad call", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(rep)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// machinesOf gives the machines of the account id on the page.
func machinesOf(p agent.AgentAccountsPage, id string) ([]string, float64) {
	for _, a := range p.Accounts {
		if a.ID == id {
			return a.Machines, a.Limits.Windows[0].UsedPercent
		}
	}
	return nil, -1
}

func TestRefreshAsksEachMember(t *testing.T) {
	tl := newTestLedger(t)
	tl.members = []string{"mbp", "mini", "mba"}
	tl.merge("mini", idRow("claude-mini", "mini", 10))
	tl.merge("mba", idRow("claude-mba", "mba", 10))
	tb := newTestBook(t, oneClaude(account(claudeID, 40, time.Time{})), nil)
	open := memberServer(t, agent.AgentAccountReport{Machine: "mini", Accounts: []agent.AgentAccount{idRow("claude-mini", "mini", 55)}, At: t0})
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	g := roster("mbp", "mbp", "mbp", "mini", "mba")
	g.bases["mini"], g.bases["mba"] = open.URL, closed.URL
	secrets := &fakeSecretReads{rows: []agent.AgentAccount{{
		ID: tokenID, Harness: "claude", Login: agent.AgentLoginToken, Machines: []string{}, ReadAt: t0, Source: agent.AgentSourceProbe,
		Origins: []agent.AgentAccountOrigin{{Kind: agent.OriginSecret, Scope: "global", Agent: "claude", Key: "CLAUDE_CODE_OAUTH_TOKEN"}},
	}}}
	rt := NewRoutes(tb.Book, tl.Ledger, secrets, g, httpRemote{http.DefaultClient}, nil, nil)
	rt.Log = quietLog()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	page := tl.Page()
	if m, used := machinesOf(page, "claude-mini"); !slices.Equal(m, []string{"mini"}) || used != 55 {
		t.Fatalf("mini %v %v", m, used)
	}
	if m, used := machinesOf(page, "claude-mba"); !slices.Equal(m, []string{"mba"}) || used != 10 {
		t.Fatalf("mba keeps its rows: %v %v", m, used)
	}
	if m, used := machinesOf(page, claudeID); !slices.Equal(m, []string{"mbp"}) || used != 40 {
		t.Fatalf("home %v %v", m, used)
	}
	if secrets.reads.Load() != 1 || !slices.ContainsFunc(page.Accounts, func(a agent.AgentAccount) bool { return a.ID == tokenID }) {
		t.Fatalf("secrets reads %d page %+v", secrets.reads.Load(), page.Accounts)
	}
}

func TestRefreshEndsInTheTimeLimit(t *testing.T) {
	tl := newTestLedger(t)
	tl.members = []string{"mbp", "mini"}
	tl.merge("mini", idRow("claude-mini", "mini", 10))
	tb := newTestBook(t, &fakeLogins{}, nil)
	asked := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		<-r.Context().Done()
	}))
	defer hang.Close()
	g := roster("mbp", "mbp", "mbp", "mini")
	g.bases["mini"] = hang.URL
	rt := NewRoutes(tb.Book, tl.Ledger, nil, g, httpRemote{http.DefaultClient}, nil, nil)
	rt.Log = quietLog()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- rt.Refresh(ctx) }()
	<-asked
	cancel() // the time limit of the caller ends
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the refresh does not end with its context")
	}
	if m, used := machinesOf(tl.Page(), "claude-mini"); !slices.Equal(m, []string{"mini"}) || used != 10 {
		t.Fatalf("mini keeps its rows: %v %v", m, used)
	}
}

func TestRefreshWithACloudAsksNoMember(t *testing.T) {
	tl := newTestLedger(t)
	tb := newTestBook(t, &fakeLogins{}, nil)
	g := roster("mini", "mbp", "mbp", "mini")
	g.g.Cloud = &fleet.GroupCloud{}
	g.bases["mini"] = "http://127.0.0.1:1"
	rt := NewRoutes(tb.Book, tl.Ledger, nil, g, failRemote{t}, nil, nil)
	if err := rt.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
}
