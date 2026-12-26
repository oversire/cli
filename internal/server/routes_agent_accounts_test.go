package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"

	agentwire "github.com/trebi-ai/agent-wire"
)

const (
	acctID   = "claude-7c1e9a40b25d3f8e3f2a"
	claudeID = "claude-0a1b2c3d4e5f60718293"
	tokenID  = "claude-ffeeddccbbaa99887766"
	self     = "mini"
)

var t0 = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

func daemonOf(m string) server.Caller {
	return server.Caller{DeviceID: "d-" + m, Kind: string(fleet.DeviceDaemon), Machine: m}
}

func samLee() string { return "Sam Lee" }

// accountGroup is a roster for the desk and the routes. bases gives the URL of each member. A nil g is no group.
type accountGroup struct {
	g     *fleet.Group
	me    string
	bases map[string]string
}

func (f accountGroup) Snapshot() (fleet.Group, bool) {
	if f.g == nil {
		return fleet.Group{}, false
	}
	return *f.g, true
}

func (f accountGroup) Self() fleet.GroupMember { return fleet.GroupMember{Machine: f.me} }

func (f accountGroup) MemberEndpoint(machine string) (string, string, bool) {
	b, ok := f.bases[machine]
	return b, "tok", ok
}

func roster(home, me string, machines ...string) accountGroup {
	g := &fleet.Group{Home: home}
	for _, m := range machines {
		g.Members = append(g.Members, fleet.GroupMember{Machine: m})
	}
	return accountGroup{g: g, me: me, bases: map[string]string{}}
}

// accountLedger is a ledger on home mini with the event rows that it writes.
type accountLedger struct {
	*agentaccount.Ledger
	t       *testing.T
	events  rows
	members []string
}

func newAccountLedger(t *testing.T) *accountLedger {
	t.Helper()
	l := &accountLedger{t: t, members: []string{"mbp", "mini"}}
	ledger, err := agentaccount.OpenLedger(agentaccount.LedgerOptions{
		Path:    filepath.Join(t.TempDir(), "agent-accounts.json"),
		Machine: func() string { return self },
		Members: func() []string { return l.members },
		Events:  &l.events,
		Remote:  direct,
		Clock:   func() time.Time { return t0 },
		Log:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	l.Ledger = ledger
	return l
}

// merge sends the accounts of machine, read now.
func (l *accountLedger) merge(machine string, accounts ...agentdef.AgentAccount) {
	l.t.Helper()
	if _, err := l.Merge(context.Background(), agentdef.AgentAccountReport{Machine: machine, Accounts: accounts, At: t0}); err != nil {
		l.t.Fatal(err)
	}
}

// take gives the rows that the ledger wrote since the last call.
func (l *accountLedger) take() []event.Draft {
	out := l.events
	l.events = nil
	return out
}

// twoWindows is a ledger with one open level.
func twoWindows(t *testing.T) *accountLedger {
	t.Helper()
	l := newAccountLedger(t)
	reset := t0.Add(2 * time.Hour)
	l.merge("mbp", loginRow("mbp", fiveHour(82, &reset), agentdef.AgentLimitWindow{Key: "weekly", Minutes: 10080, UsedPercent: 40}))
	l.take()
	return l
}

func loginRow(machine string, windows ...agentdef.AgentLimitWindow) agentdef.AgentAccount {
	return agentdef.AgentAccount{
		ID: acctID, Harness: "claude", Login: agentdef.AgentLoginSubscription, Plan: "max",
		Origins:  []agentdef.AgentAccountOrigin{{Kind: agentdef.OriginLogin, Machine: machine, Home: agentdef.OriginHomeUser}},
		Machines: []string{machine},
		Limits:   &agentdef.AgentLimits{Windows: windows},
		ReadAt:   t0, Source: agentdef.AgentSourceProbe,
	}
}

func fiveHour(used float64, resetsAt *time.Time) agentdef.AgentLimitWindow {
	return agentdef.AgentLimitWindow{Key: "five_hour", Minutes: 300, UsedPercent: used, ResetsAt: resetsAt}
}

func idRow(id, machine string, used float64) agentdef.AgentAccount {
	r := loginRow(machine, fiveHour(used, nil))
	r.ID = id
	return r
}

func reportBody(t *testing.T, machine string, accounts ...agentdef.AgentAccount) string {
	t.Helper()
	b, err := json.Marshal(agentdef.AgentAccountReport{Machine: machine, Accounts: accounts, At: t0})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// loginsFake is a Logins with fixed logins and one account. It counts the reads.
type loginsFake struct {
	list    []agentaccount.Login
	account agentwire.Account
	reads   atomic.Int32
}

func (f *loginsFake) Logins(context.Context) ([]agentaccount.Login, error) {
	return slices.Clone(f.list), nil
}

func (f *loginsFake) Cached(context.Context, agentaccount.Login) (agentwire.Account, bool) {
	return agentwire.Account{}, false
}

func (f *loginsFake) Read(context.Context, agentaccount.Login) (agentwire.Account, error) {
	f.reads.Add(1)
	return f.account, nil
}

func (f *loginsFake) Binary(context.Context, string) (string, bool) { return "", false }

// oneClaude is one ready claude login.
func oneClaude(used float64) *loginsFake {
	return &loginsFake{
		list: []agentaccount.Login{{Harness: "claude", Home: agentdef.OriginHomeUser, Ready: true}},
		account: agentwire.Account{
			ID: claudeID, Harness: agentwire.Claude, Login: agentwire.LoginSubscription, Plan: "max", ReadAt: t0,
			Limits: &agentwire.Limits{Windows: []agentwire.LimitWindow{{Key: "five_hour", Minutes: 300, UsedPercent: used}}},
		},
	}
}

func accountBook(logins *loginsFake) *agentaccount.Book {
	return agentaccount.NewBook(agentaccount.BookOptions{
		Machine: "mbp", Logins: logins,
		Clock:   func() time.Time { return t0 },
		Log:     slog.New(slog.DiscardHandler),
		Environ: func() []string { return nil },
	})
}

type accountSecrets interface {
	ReadNow(context.Context)
	Rows() []agentdef.AgentAccount
}

// secretReadsFake counts the reads and gives fixed rows.
type secretReadsFake struct {
	reads atomic.Int32
	rows  []agentdef.AgentAccount
}

func (f *secretReadsFake) ReadNow(context.Context)       { f.reads.Add(1) }
func (f *secretReadsFake) Rows() []agentdef.AgentAccount { return f.rows }

func accountDesk(book *agentaccount.Book, l *accountLedger, secrets accountSecrets, g accountGroup, human func() string) *agentaccount.Desk {
	var ledger *agentaccount.Ledger
	if l != nil {
		ledger = l.Ledger
	}
	d := agentaccount.NewDesk(book, ledger, secrets, g, direct, human)
	d.Log = slog.New(slog.DiscardHandler)
	return d
}

// accountAPI serves the account routes of one daemon with no forward.
func accountAPI(book *agentaccount.Book, l *accountLedger, g accountGroup, human func() string) []server.Route {
	d := accountDesk(book, l, nil, g, human)
	var ledger *agentaccount.Ledger
	if l != nil {
		ledger = l.Ledger
	}
	return server.AgentAccountRoutes(d, ledger, nil, g, nil)
}

// callRoutes sends one request to the routes as caller c.
func callRoutes(routes []server.Route, c server.Caller, method, path, body string, header ...string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req.WithContext(server.WithCaller(req.Context(), c)))
	return w
}

func decodePage(t *testing.T, body []byte) agentdef.AgentAccountsPage {
	t.Helper()
	var p agentdef.AgentAccountsPage
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("page %s: %v", body, err)
	}
	return p
}

const notHomeMini = `{"error":"mini is home","home":"mini"}`

func TestListOnHome(t *testing.T) {
	api := accountAPI(nil, newAccountLedger(t), roster("mini", "mini", "mini", "mbp"), samLee)
	w := callRoutes(api, loopback, "GET", "/v1/agent-accounts", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	p := decodePage(t, w.Body.Bytes())
	if p.Levels != agentdef.DefaultAgentLimitLevels || p.Home != "mini" || p.Accounts == nil || p.Acks == nil {
		t.Fatalf("page %+v", p)
	}
}

func TestListOnAMember(t *testing.T) {
	api := accountAPI(nil, newAccountLedger(t), roster("mini", "mbp", "mini", "mbp"), samLee)
	for _, path := range []string{"/v1/agent-accounts", "/v1/agent-accounts?refresh=1"} {
		w := callRoutes(api, appCaller, "GET", path, "")
		if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != notHomeMini {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestListWithoutAGroup(t *testing.T) {
	l := newAccountLedger(t)
	l.merge("mini", loginRow("mini", fiveHour(20, nil)))
	w := callRoutes(accountAPI(nil, l, accountGroup{me: "mini"}, samLee), loopback, "GET", "/v1/agent-accounts", "")
	if p := decodePage(t, w.Body.Bytes()); w.Code != http.StatusOK || len(p.Accounts) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestListWithACloudHome(t *testing.T) {
	l := newAccountLedger(t)
	l.merge("mbp", loginRow("mbp", fiveHour(20, nil)))
	g := roster("mini", "mbp", "mini", "mbp")
	g.g.Cloud = &fleet.GroupCloud{}
	w := callRoutes(accountAPI(nil, l, g, samLee), daemonOf("mini"), "GET", "/v1/agent-accounts", "")
	if p := decodePage(t, w.Body.Bytes()); w.Code != http.StatusOK || len(p.Accounts) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestListRefresh(t *testing.T) {
	logins := oneClaude(40)
	api := accountAPI(accountBook(logins), newAccountLedger(t), accountGroup{me: "mbp"}, samLee)
	if w := callRoutes(api, loopback, "GET", "/v1/agent-accounts", ""); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if n := logins.reads.Swap(0); n != 0 {
		t.Fatalf("reads with no refresh: %d", n)
	}
	w := callRoutes(api, loopback, "GET", "/v1/agent-accounts?refresh=1", "")
	if n := logins.reads.Load(); w.Code != http.StatusOK || n != 1 {
		t.Fatalf("%d reads %d", w.Code, n)
	}
	if p := decodePage(t, w.Body.Bytes()); len(p.Accounts) != 1 || p.Accounts[0].ID != claudeID {
		t.Fatalf("page %s", w.Body)
	}
}

func TestAckRoute(t *testing.T) {
	l := twoWindows(t)
	api := accountAPI(nil, l, roster("mini", "mini", "mini", "mbp"), samLee)
	body := `{"account":"` + acctID + `","window":"five_hour","via":"cli"}`
	w := callRoutes(api, loopback, "POST", "/v1/agent-accounts/ack", body)
	var res agentdef.AgentAccountAckResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); w.Code != http.StatusOK || err != nil || len(res.Acks) != 1 || res.Acks[0].By != "Sam Lee" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := l.take()
	if len(got) != 1 || got[0].Kind != agentdef.KindLimitsAcknowledged || got[0].Via != "cli" || got[0].ActorType != event.ActorHuman {
		t.Fatalf("rows %+v", got)
	}
	cases := []struct {
		name string
		body string
		code int
	}{
		{"unknown account", `{"account":"codex-0000"}`, http.StatusNotFound},
		{"unknown window", `{"account":"` + acctID + `","window":"monthly"}`, http.StatusNotFound},
		{"bad window", `{"account":"` + acctID + `","window":"Weekly"}`, http.StatusBadRequest},
		{"bad account", `{"account":"a/../b"}`, http.StatusBadRequest},
		{"bad level", `{"level":"ok"}`, http.StatusBadRequest},
		{"bad json", `{"account":`, http.StatusBadRequest},
	}
	for _, c := range cases {
		if w := callRoutes(api, loopback, "POST", "/v1/agent-accounts/ack", c.body); w.Code != c.code {
			t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	if w := callRoutes(api, daemonOf("mbp"), "POST", "/v1/agent-accounts/ack", `{}`); w.Code != http.StatusForbidden {
		t.Fatalf("daemon: %d %s", w.Code, w.Body)
	}
	member := accountAPI(nil, l, roster("mini", "mbp", "mini", "mbp"), samLee)
	if w := callRoutes(member, loopback, "POST", "/v1/agent-accounts/ack", `{}`); w.Code != http.StatusConflict {
		t.Fatalf("member: %d %s", w.Code, w.Body)
	}
}

func TestAckRouteByAnAgent(t *testing.T) {
	l := twoWindows(t)
	api := accountAPI(nil, l, roster("mini", "mini", "mini", "mbp"), samLee)
	w := callRoutes(api, loopback, "POST", "/v1/agent-accounts/ack", `{"via":"cli","agent":"claude/5b1e2c4d"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := l.take(); len(got) != 1 || got[0].ActorType != event.ActorAgent || got[0].Actor != "claude/5b1e2c4d" {
		t.Fatalf("rows %+v", got)
	}
}

// The levels route shows who calls in the row that it writes.
func TestLevelsRouteActor(t *testing.T) {
	cli := server.Caller{DeviceID: "D9", Name: "oversire CLI on mba", Kind: string(fleet.DeviceCLI), Machine: "mba"}
	for _, c := range []struct {
		name       string
		caller     server.Caller
		human      func() string
		via, agent string
		want       event.Draft
	}{
		{"loopback, no name", loopback, nil, "", "", event.Draft{ActorType: event.ActorHuman, Actor: "mini", Via: "cli", Summary: "Limits settings changed from mini"}},
		{"app", appCaller, samLee, "", "", event.Draft{ActorType: event.ActorHuman, Actor: "Sam Lee", Via: "app@mbp", Summary: "Limits settings changed from mbp"}},
		{"agent in the app", appCaller, samLee, "app@mbp", "codex/77", event.Draft{ActorType: event.ActorAgent, Actor: "codex/77", Via: "app@mbp", Summary: "Limits settings changed from mbp"}},
		{"agent of a CLI client", cli, samLee, "", "claude/5b1e", event.Draft{ActorType: event.ActorAgent, Actor: "claude/5b1e", Via: "cli@mba", Summary: "Limits settings changed from mba"}},
		{"person of a CLI client", cli, samLee, "", "", event.Draft{ActorType: event.ActorHuman, Actor: "Sam Lee", Via: "cli@mba", Summary: "Limits settings changed from mba"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newAccountLedger(t)
			api := accountAPI(nil, l, roster("mini", "mini", "mini", "mbp"), c.human)
			var header []string
			if c.agent != "" {
				header = []string{app.AgentHeader, c.agent}
			}
			w := callRoutes(api, c.caller, "PUT", "/v1/agent-accounts/levels", `{"warnAt":60,"highAt":85,"via":"`+c.via+`"}`, header...)
			got := l.take()
			if w.Code != http.StatusOK || len(got) != 1 {
				t.Fatalf("%d %s %+v", w.Code, w.Body, got)
			}
			who := event.Draft{ActorType: got[0].ActorType, Actor: got[0].Actor, Via: got[0].Via, Summary: got[0].Summary}
			if fmt.Sprintf("%+v", who) != fmt.Sprintf("%+v", c.want) {
				t.Fatalf("who = %+v", who)
			}
		})
	}
}

func TestLevelsRoute(t *testing.T) {
	l := newAccountLedger(t)
	api := accountAPI(nil, l, roster("mini", "mini", "mini", "mbp"), samLee)
	w := callRoutes(api, appCaller, "PUT", "/v1/agent-accounts/levels", `{"warnAt":60,"highAt":85,"via":"app@mbp"}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"warnAt":60,"highAt":85}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	got := l.take()
	if len(got) != 1 || got[0].Kind != settings.KindSettingsChanged || got[0].Via != "app@mbp" || !strings.Contains(string(got[0].Payload), `"from":"mbp"`) {
		t.Fatalf("rows %+v", got)
	}
	if p := l.Page(); p.Levels.WarnAt != 60 || p.Levels.HighAt != 85 {
		t.Fatalf("levels %+v", p.Levels)
	}
	if w := callRoutes(api, appCaller, "PUT", "/v1/agent-accounts/levels", `{"warnAt":90,"highAt":70}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Warn at") {
		t.Fatalf("bad levels: %d %s", w.Code, w.Body)
	}
	if w := callRoutes(api, daemonOf("mbp"), "PUT", "/v1/agent-accounts/levels", `{"warnAt":60,"highAt":85}`); w.Code != http.StatusForbidden {
		t.Fatalf("daemon: %d %s", w.Code, w.Body)
	}
}

func TestReportNeedsADaemonCredential(t *testing.T) {
	api := accountAPI(nil, newAccountLedger(t), roster("mini", "mini", "mini", "mbp"), nil)
	cases := []struct {
		name   string
		caller server.Caller
		body   string
		code   int
		text   string
	}{
		{"loopback", loopback, "mbp", 403, "only a daemon of the group reports agent accounts"},
		{"app", appCaller, "mbp", 403, "only a daemon of the group reports agent accounts"},
		{"other machine", daemonOf("mbp"), "mini", 403, "its own machine"},
		{"own machine", daemonOf("mbp"), "mbp", 200, `"accounts"`},
	}
	for _, c := range cases {
		w := callRoutes(api, c.caller, "POST", "/v1/agent-accounts/report", reportBody(t, c.body, loginRow(c.body, fiveHour(20, nil))))
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.text) {
			t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	var page agentdef.AgentAccountsPage
	w := callRoutes(api, daemonOf("mbp"), "POST", "/v1/agent-accounts/report", reportBody(t, "mbp", loginRow("mbp", fiveHour(20, nil))))
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Accounts) != 1 || page.Accounts[0].Machines[0] != "mbp" {
		t.Fatalf("page %s %v", w.Body, err)
	}
}

func TestReportOnAMember(t *testing.T) {
	api := accountAPI(nil, newAccountLedger(t), roster("mini", "mbp", "mini", "mbp"), nil)
	w := callRoutes(api, daemonOf("mba"), "POST", "/v1/agent-accounts/report", reportBody(t, "mba"))
	if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != notHomeMini {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestReportWithoutAGroupOrWithACloud(t *testing.T) {
	cloud := roster("mini", "mbp", "mini", "mbp")
	cloud.g.Cloud = &fleet.GroupCloud{}
	for name, g := range map[string]accountGroup{"no group": {me: "mbp"}, "cloud": cloud} {
		api := accountAPI(nil, newAccountLedger(t), g, nil)
		w := callRoutes(api, daemonOf("mbp"), "POST", "/v1/agent-accounts/report", reportBody(t, "mbp", loginRow("mbp")))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestReportLimits(t *testing.T) {
	const maxAccounts = 100
	api := accountAPI(nil, newAccountLedger(t), roster("mini", "mini", "mini", "mbp"), nil)
	many := make([]agentdef.AgentAccount, maxAccounts+1)
	for i := range many {
		many[i] = idRow(fmt.Sprintf("claude-%03d", i), "mbp", 1)
	}
	noOrigin := loginRow("mbp")
	noOrigin.Origins = nil
	cases := []struct {
		name string
		body string
		code int
	}{
		{"101 accounts", reportBody(t, "mbp", many...), 400},
		{"bad id", reportBody(t, "mbp", idRow("claude/../x", "mbp", 1)), 400},
		{"empty id", reportBody(t, "mbp", idRow("", "mbp", 1)), 400},
		{"no origin", reportBody(t, "mbp", noOrigin), 400},
		{"2 MiB", reportBody(t, "mbp") + strings.Repeat(" ", 2<<20), 413},
		{"100 accounts", reportBody(t, "mbp", many[:maxAccounts]...), 200},
	}
	for _, c := range cases {
		if w := callRoutes(api, daemonOf("mbp"), "POST", "/v1/agent-accounts/report", c.body); w.Code != c.code {
			t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
}

func TestReadOnlyForHome(t *testing.T) {
	logins := oneClaude(10)
	api := accountAPI(accountBook(logins), nil, roster("mini", "mbp", "mini", "mbp", "mba"), nil)
	for name, c := range map[string]server.Caller{"mba": daemonOf("mba"), "loopback": loopback, "app": appCaller} {
		if w := callRoutes(api, c, "POST", "/v1/agent-accounts/read", ""); w.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if n := logins.reads.Load(); n != 0 {
		t.Fatalf("reads before home asks: %d", n)
	}
	w := callRoutes(api, daemonOf("mini"), "POST", "/v1/agent-accounts/read", "")
	var rep agentdef.AgentAccountReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); w.Code != 200 || err != nil || rep.Machine != "mbp" || len(rep.Accounts) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if n := logins.reads.Load(); n != 1 {
		t.Fatalf("reads %d", n)
	}
}

// memberServer answers the read route with the report of a member.
func memberServer(t *testing.T, rep agentdef.AgentAccountReport) *httptest.Server {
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
func machinesOf(p agentdef.AgentAccountsPage, id string) ([]string, float64) {
	for _, a := range p.Accounts {
		if a.ID == id {
			return a.Machines, a.Limits.Windows[0].UsedPercent
		}
	}
	return nil, -1
}

func TestRefreshAsksEachMember(t *testing.T) {
	l := newAccountLedger(t)
	l.members = []string{"mbp", "mini", "mba"}
	l.merge("mini", idRow("claude-mini", "mini", 10))
	l.merge("mba", idRow("claude-mba", "mba", 10))
	open := memberServer(t, agentdef.AgentAccountReport{Machine: "mini", Accounts: []agentdef.AgentAccount{idRow("claude-mini", "mini", 55)}, At: t0})
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	g := roster("mbp", "mbp", "mbp", "mini", "mba")
	g.bases["mini"], g.bases["mba"] = open.URL, closed.URL
	secrets := &secretReadsFake{rows: []agentdef.AgentAccount{{
		ID: tokenID, Harness: "claude", Login: agentdef.AgentLoginToken, Machines: []string{}, ReadAt: t0, Source: agentdef.AgentSourceProbe,
		Origins: []agentdef.AgentAccountOrigin{{Kind: agentdef.OriginSecret, Scope: "global", Agent: "claude", Key: "CLAUDE_CODE_OAUTH_TOKEN"}},
	}}}
	desk := accountDesk(accountBook(oneClaude(40)), l, secrets, g, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := desk.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	page := l.Page()
	if m, used := machinesOf(page, "claude-mini"); !slices.Equal(m, []string{"mini"}) || used != 55 {
		t.Fatalf("mini %v %v", m, used)
	}
	if m, used := machinesOf(page, "claude-mba"); !slices.Equal(m, []string{"mba"}) || used != 10 {
		t.Fatalf("mba keeps its rows: %v %v", m, used)
	}
	if m, used := machinesOf(page, claudeID); !slices.Equal(m, []string{"mbp"}) || used != 40 {
		t.Fatalf("home %v %v", m, used)
	}
	if secrets.reads.Load() != 1 || !slices.ContainsFunc(page.Accounts, func(a agentdef.AgentAccount) bool { return a.ID == tokenID }) {
		t.Fatalf("secrets reads %d page %+v", secrets.reads.Load(), page.Accounts)
	}
}

func TestRefreshEndsInTheTimeLimit(t *testing.T) {
	l := newAccountLedger(t)
	l.members = []string{"mbp", "mini"}
	l.merge("mini", idRow("claude-mini", "mini", 10))
	asked := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(asked)
		<-r.Context().Done()
	}))
	defer hang.Close()
	g := roster("mbp", "mbp", "mbp", "mini")
	g.bases["mini"] = hang.URL
	desk := accountDesk(accountBook(&loginsFake{}), l, nil, g, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- desk.Refresh(ctx) }()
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
	if m, used := machinesOf(l.Page(), "claude-mini"); !slices.Equal(m, []string{"mini"}) || used != 10 {
		t.Fatalf("mini keeps its rows: %v %v", m, used)
	}
}

func TestRefreshWithACloudAsksNoMember(t *testing.T) {
	var asked atomic.Int32
	member := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	defer member.Close()
	g := roster("mini", "mbp", "mbp", "mini")
	g.g.Cloud = &fleet.GroupCloud{}
	g.bases["mini"] = member.URL
	desk := accountDesk(accountBook(&loginsFake{}), newAccountLedger(t), nil, g, nil)
	if err := desk.Refresh(context.Background()); err != nil || asked.Load() != 0 {
		t.Fatal(err, asked.Load())
	}
}

func TestTakeHomeCopiesAcksAndLevels(t *testing.T) {
	old := agentdef.AgentAccountsPage{
		Accounts: []agentdef.AgentAccount{},
		Acks: []agentdef.AgentAccountAck{{
			Account: "codex-4b8d0e6f1a2c9e7d5b31", Window: "weekly", Level: agentdef.AgentLevelHigh, By: "Sam Lee", At: t0,
		}},
		Levels: agentdef.AgentLimitLevels{WarnAt: 60, HighAt: 85},
		Home:   "mbp",
	}
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/agent-accounts" {
			http.NotFound(w, r)
			return
		}
		server.WriteJSON(w, http.StatusOK, old)
	}))
	defer srv.Close()

	l := newAccountLedger(t)
	records, offline, err := l.TakeHome(context.Background(), srv.URL, "tok")
	if err != nil || offline || records != 2 || auth != "Bearer tok" {
		t.Fatalf("records %d, offline %v, err %v, auth %q", records, offline, err, auth)
	}
	page := l.Page()
	if page.Levels != old.Levels || len(page.Acks) != 1 || page.Acks[0].Account != old.Acks[0].Account {
		t.Fatalf("page %+v", page)
	}
	// The ack of an account that is not reported yet stays until its member reports.
	l.merge(self)
	if len(l.Page().Acks) != 1 {
		t.Fatal("the taken ack is gone")
	}
	if records, _, _ := l.TakeHome(context.Background(), srv.URL, "tok"); records != 0 {
		t.Fatalf("a second take: %d records", records)
	}
}

func TestTakeHomeOffline(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	records, offline, err := newAccountLedger(t).TakeHome(context.Background(), base, "tok")
	if err != nil || !offline || records != 0 {
		t.Fatalf("records %d, offline %v, err %v", records, offline, err)
	}
}

type noSecretKeys struct{}

func (noSecretKeys) List() []agentdef.AgentSecretKey { return nil }

// accountDefs is a home with a store of defined accounts.
type accountDefs struct {
	t       *testing.T
	records *fleet.Records
	defs    *agentaccount.Defs
	ledger  *accountLedger
}

func newAccountDefs(t *testing.T) *accountDefs {
	t.Helper()
	records, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), nil, func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = records.Close() })
	f := &accountDefs{t: t, records: records, ledger: newAccountLedger(t)}
	f.defs = agentaccount.NewDefs(records, noSecretKeys{}, f.ledger.Ledger, &f.ledger.events,
		func() string { return "dev-home" }, func() time.Time { return t0 })
	f.defs.WithChecks(nil, nil, func() string { return self })
	f.ledger.SetDefined(f.defs)
	return f
}

// serve runs the account routes for the caller, like the server does.
func (f *accountDefs) serve(fwd *server.Forward, caller server.Caller) *httptest.Server {
	f.t.Helper()
	g := accountGroup{me: self}
	mux := http.NewServeMux()
	for _, r := range server.AgentAccountRoutes(accountDesk(nil, f.ledger, nil, g, samLee), f.ledger.Ledger, f.defs, g, fwd) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(server.WithCaller(r.Context(), caller)))
	}))
	f.t.Cleanup(srv.Close)
	return srv
}

// apply writes one record of the shared agent name like the app does.
func (f *accountDefs) apply(name string, op fleet.StoreOp) {
	f.t.Helper()
	op.Schema, op.Collection, op.ID, op.Device = fleet.StoreSchema, agentdef.CollectionAgents, name, "app"
	if res, err := f.records.Apply([]fleet.StoreOp{op}); err != nil || len(res.Accepted) != 1 {
		f.t.Fatalf("agent record: %v %+v", err, res)
	}
}

// doReq sends one request to a server, as a client of the daemon does.
func doReq(t *testing.T, method, url, body string, header ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

const subscriptionDef = `{"harness":"claude","provider":"anthropic","login":"subscription","env":[]}`

func TestDefsRoutes(t *testing.T) {
	f := newAccountDefs(t)
	srv := f.serve(nil, loopback)
	body := `{"id":"claude:btd","harness":"claude","provider":"anthropic","login":"oauth","secretKey":"CLAUDE_CODE_OAUTH_TOKEN","env":[]}`
	if code, out := doReq(t, "PUT", srv.URL+"/v1/agent-accounts/claude:btd", body); code != 200 || !strings.Contains(out, `"agents":[]`) {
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
		if code, out := doReq(t, c.method, srv.URL+c.path, c.body); code != c.want {
			t.Errorf("%s: %s %s = %d %s", name, c.method, c.path, code, out)
		}
	}
	if p := f.ledger.Page(); p.Levels.WarnAt != 60 {
		t.Errorf("the levels route did not run: %+v", p.Levels)
	}
	code, out := doReq(t, "GET", srv.URL+"/v1/agent-accounts", "")
	var page agentdef.AgentAccountsPage
	if err := json.Unmarshal([]byte(out), &page); code != 200 || err != nil || len(page.Defined) != 1 {
		t.Fatalf("page = %d %s", code, out)
	}
}

func TestDefsRoutesHumanOnly(t *testing.T) {
	f := newAccountDefs(t)
	srv := f.serve(nil, loopback)
	url := srv.URL + "/v1/agent-accounts/claude:btd"
	doReq(t, "PUT", url, subscriptionDef)
	if code, out := doReq(t, "DELETE", url, "", app.AgentHeader, "claude/s1"); code != 403 {
		t.Fatalf("delete by an agent = %d %s", code, out)
	}
	rec, _ := json.Marshal(agentdef.AgentDef{Name: "a", CLI: "claude", Account: "claude:btd", Env: []agentdef.AgentEnvVar{}, UpdatedAt: t0})
	f.apply("a", fleet.StoreOp{Op: fleet.StorePut, Record: rec, HLC: "000001796040000000-000000-app"})
	if code, out := doReq(t, "DELETE", url, ""); code != 409 || !strings.Contains(out, "a") {
		t.Fatalf("delete in use = %d %s", code, out)
	}
	f.apply("a", fleet.StoreOp{Op: fleet.StoreDelete, HLC: "000001896040000000-000000-app"})
	if code, out := doReq(t, "DELETE", url, ""); code != 204 {
		t.Fatalf("delete = %d %s", code, out)
	}
}

func TestAccountPutAllFieldsByAgent(t *testing.T) {
	f := newAccountDefs(t)
	url := f.serve(nil, loopback).URL + "/v1/agent-accounts/claude:btd"
	if code, out := doReq(t, "PUT", url, subscriptionDef, app.AgentHeader, "claude/s1"); code != 200 {
		t.Fatalf("create = %d %s", code, out)
	}
	f.ledger.take()
	body := `{"harness":"claude","provider":"zai","login":"api_key","secretKey":"ANTHROPIC_AUTH_TOKEN","baseUrl":"https://proxy.example.com/api","label":"BTD",
		"models":{"opus":"m"},"region":"us","machines":["mini"],"env":[{"key":"A","value":"1","secret":false}]}`
	if code, out := doReq(t, "PUT", url, body, app.AgentHeader, "claude/s1"); code != 200 {
		t.Fatalf("put = %d %s", code, out)
	}
	got := f.ledger.take()
	if len(got) != 1 || got[0].ActorType != event.ActorAgent || got[0].Actor != "claude/s1" {
		t.Fatalf("rows = %+v", got)
	}
	var pl struct{ Fields []string }
	_ = json.Unmarshal(got[0].Payload, &pl)
	if fields := strings.Join(pl.Fields, ","); fields != "label,provider,login,secretKey,baseUrl,region,models,env,machines" {
		t.Fatalf("fields = %s", fields)
	}
}

// forwardHome is the group of the member mba with the home at base.
type forwardHome struct{ base string }

func (h forwardHome) MirrorHome() (string, string, bool) { return h.base, "tok", false }
func (h forwardHome) Info() (string, string)             { return "g", "mini" }
func (h forwardHome) Self() fleet.GroupMember            { return fleet.GroupMember{Machine: "mba"} }

func TestDefsRoutesForwardOnMember(t *testing.T) {
	f := newAccountDefs(t)
	home := f.serve(nil, daemonOf("mba"))
	fwd := server.NewForward(forwardHome{base: home.URL}, &http.Client{Timeout: 5 * time.Second})
	member := f.serve(fwd, loopback).URL + "/v1/agent-accounts"
	if code, out := doReq(t, "PUT", member+"/claude:btd", subscriptionDef, app.AgentHeader, "claude/s1"); code != 200 {
		t.Fatalf("put = %d %s", code, out)
	}
	got := f.ledger.take()
	if len(got) != 1 || got[0].ActorType != event.ActorAgent || got[0].Via != "cli@mba" {
		t.Fatalf("rows = %+v", got)
	}
	if code, _ := doReq(t, "DELETE", member+"/claude:btd", "", app.AgentHeader, "claude/s1"); code != 403 {
		t.Fatalf("delete by an agent = %d", code)
	}
	// The limits routes work on a member too.
	for _, c := range [][3]string{{"GET", "", ""}, {"PUT", "/levels", `{"warnAt":50,"highAt":80}`}, {"POST", "/ack", `{}`}} {
		if code, out := doReq(t, c[0], member+c[1], c[2]); code != 200 {
			t.Errorf("%s %s = %d %s", c[0], c[1], code, out)
		}
	}
	if got := f.ledger.take(); len(got) != 1 || got[0].Via != "cli@mba" || got[0].Kind != settings.KindSettingsChanged {
		t.Errorf("levels rows = %+v", got)
	}
	if code, _ := doReq(t, "PUT", home.URL+"/v1/agent-accounts/levels", `{"warnAt":50,"highAt":80}`); code != 403 {
		t.Errorf("a daemon without a forward = %d", code)
	}
}
