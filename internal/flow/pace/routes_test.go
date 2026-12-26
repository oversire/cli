package pace_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
)

// routesGroup is a Group with a fixed roster.
type routesGroup struct {
	g  *fleet.Group
	me string
}

func (f routesGroup) Snapshot() (fleet.Group, bool) {
	if f.g == nil {
		return fleet.Group{}, false
	}
	return *f.g, true
}

func (f routesGroup) Self() fleet.GroupMember { return fleet.GroupMember{Machine: f.me} }

func (f routesGroup) MemberEndpoint(string) (string, string, bool) { return "", "", false }

var (
	loopback = server.Caller{Loopback: true}
	appMBP   = server.Caller{DeviceID: "d-app", Kind: string(fleet.DeviceApp), Machine: "mbp"}
	daemonOf = func(m string) server.Caller {
		return server.Caller{DeviceID: "d-" + m, Kind: string(fleet.DeviceDaemon), Machine: m}
	}
)

// call sends one request to the routes as caller c.
func call(rt []server.Route, c server.Caller, method, path string, body []byte) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, r := range rt {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req = req.WithContext(server.WithCaller(req.Context(), c))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func settingsBody(t *testing.T, s pace.PaceSettings) []byte {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decodePage(t *testing.T, body []byte) pace.PacePage {
	t.Helper()
	var p pace.PacePage
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("page %s: %v", body, err)
	}
	return p
}

// rig is what these tests use of the rig of package pace.
type rig interface {
	Book() *pace.Book
	Settings() *pace.Store
	Events() pace.Events
	TakeRows() []event.Draft
	SetAccounts(...agent.AgentAccount)
}

// routesRig is a rig with two accounts: pace.GLM ahead and codex unread, and the routes of home mini.
func routesRig(t *testing.T, g routesGroup) (rig, []server.Route) {
	t.Helper()
	r := pace.NewRig(t)
	r.SetAccounts(
		pace.Acct(pace.GLM, pace.Limits(false, pace.Win(300, 45, 193))),
		agent.AgentAccount{ID: "codex-4b8d0e6f1a2c9e7d5b31", Harness: "codex", Plan: "plus", Machines: []string{"mbp"}, ReadAt: pace.T0, Source: agent.AgentSourceProbe,
			Error: &agent.AgentAccountError{Code: agent.AccountErrUnsupported}},
	)
	return r, server.PaceRoutes(r.Book(), r.Settings(), g, r.Events(), func() time.Time { return pace.T0 }, nil)
}

func TestPaceRoutesFilterByAccount(t *testing.T) {
	_, rt := routesRig(t, routesGroup{})
	w := call(rt, loopback, "GET", "/v1/pace", nil)
	p := decodePage(t, w.Body.Bytes())
	if w.Code != http.StatusOK || p.Home != "mini" || !p.At.Equal(pace.T0) || len(p.Accounts) != 2 ||
		p.Accounts[0].Account != pace.GLM || p.Accounts[0].State != pace.PaceAhead || p.Accounts[1].State != pace.PaceUnread ||
		!reflect.DeepEqual(p.Settings, pace.DefaultPaceSettings()) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = call(rt, loopback, "GET", "/v1/pace?account="+pace.GLM, nil)
	if p := decodePage(t, w.Body.Bytes()); w.Code != http.StatusOK || len(p.Accounts) != 1 || p.Accounts[0].Account != pace.GLM {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := call(rt, loopback, "GET", "/v1/pace?account=codex-0000", nil); w.Code != http.StatusOK || len(decodePage(t, w.Body.Bytes()).Accounts) != 0 {
		t.Fatalf("an unknown account gives an empty list: %d %s", w.Code, w.Body)
	}
	if w := call(rt, loopback, "GET", "/v1/pace?account=a/../b", nil); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not valid") {
		t.Fatalf("bad id: %d %s", w.Code, w.Body)
	}
}

func TestPaceSettingsRouteWritesSettingsChanged(t *testing.T) {
	r, rt := routesRig(t, routesGroup{})
	s := r.Settings().Get()
	s.On = false
	w := call(rt, loopback, "PUT", "/v1/pace/settings?by=cli", settingsBody(t, s))
	var out pace.PaceSettings
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil || out.Revision != 1 || out.On || out.UpdatedBy != "cli@mini" {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
	rows := r.TakeRows()
	var p struct {
		Section string
		Keys    []string
		From    string
	}
	if len(rows) != 1 || rows[0].Kind != settings.KindSettingsChanged || rows[0].ActorType != event.ActorHuman || rows[0].Via != "cli" ||
		rows[0].ID != "pace:mini:settings:1" || rows[0].Summary != "Pacing settings changed from mini" {
		t.Fatalf("rows %+v", rows)
	}
	if json.Unmarshal(rows[0].Payload, &p) != nil || p.Section != "pace" || len(p.Keys) != 1 || p.Keys[0] != "on" || p.From != "mini" {
		t.Fatalf("payload %s", rows[0].Payload)
	}
	// A PUT with no change writes no row. An app on another Mac signs with its machine.
	w = call(rt, appMBP, "PUT", "/v1/pace/settings", settingsBody(t, out))
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || out.UpdatedBy != "app@mbp" || len(r.TakeRows()) != 0 {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
	// A change of the settings of one account names the key accounts.
	out.Accounts = []pace.PaceAccountSetting{{Account: pace.GLM, Off: true}}
	call(rt, appMBP, "PUT", "/v1/pace/settings", settingsBody(t, out))
	if rows = r.TakeRows(); len(rows) != 1 || json.Unmarshal(rows[0].Payload, &p) != nil || len(p.Keys) != 1 || p.Keys[0] != "accounts" || p.From != "mbp" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestPaceSettingsRouteRefusesADaemon(t *testing.T) {
	r, rt := routesRig(t, routesGroup{})
	s := r.Settings().Get()
	if w := call(rt, daemonOf("mbp"), "PUT", "/v1/pace/settings", settingsBody(t, s)); w.Code != http.StatusForbidden {
		t.Fatalf("daemon: %d %s", w.Code, w.Body)
	}
	if w := call(rt, loopback, "PUT", "/v1/pace/settings", []byte(`{"revision":0,"extra":1}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", w.Code, w.Body)
	}
	s.Margin = 21
	if w := call(rt, loopback, "PUT", "/v1/pace/settings", settingsBody(t, s)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "margin") {
		t.Fatalf("bad value: %d %s", w.Code, w.Body)
	}
	s = r.Settings().Get()
	if w := call(rt, loopback, "PUT", "/v1/pace/settings", settingsBody(t, s)); w.Code != http.StatusOK {
		t.Fatalf("first put: %d %s", w.Code, w.Body)
	}
	w := call(rt, loopback, "PUT", "/v1/pace/settings", settingsBody(t, s))
	var body struct {
		Error   string
		Current pace.PaceSettings
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusConflict || err != nil || body.Error == "" || body.Current.Revision != 1 {
		t.Fatalf("stale: %d %s %v", w.Code, w.Body, err)
	}
}

func TestPaceRoutesOnAMemberAnswer409(t *testing.T) {
	r, rt := routesRig(t, routesGroup{g: &fleet.Group{Home: "mini"}, me: "mbp"})
	for _, c := range []struct{ method, path string }{{"GET", "/v1/pace"}, {"PUT", "/v1/pace/settings"}} {
		body := []byte(nil)
		if c.method == "PUT" {
			body = settingsBody(t, pace.DefaultPaceSettings())
		}
		if w := call(rt, loopback, c.method, c.path, body); w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != `{"error":"mini is home","home":"mini"}` {
			t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	// On a member the book does nothing.
	if page := r.Book().Page(""); len(page.Accounts) != 0 || len(r.TakeRows()) != 0 {
		t.Fatalf("page %+v", page)
	}
}

func TestKeeperGateRoute(t *testing.T) {
	r := pace.NewGateRig(t, nil, nil)
	r.Session("cli:s1", "s1", "claude", agent.RuntimeCLI, "", pace.GLM)
	routes := server.PaceGateRoutes(r.Keeper())
	if len(routes) != 1 || routes[0].Pattern != "POST /v1/pace/gate" || routes[0].Access != server.LoopbackOnly {
		t.Fatalf("routes %+v", routes)
	}
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	post := func(body string) (int, pace.PaceGateAnswer) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/pace/gate", strings.NewReader(body)).WithContext(server.WithCaller(context.Background(), loopback))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var a pace.PaceGateAnswer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		return w.Code, a
	}
	st := r.SetUse(52)
	code, a := post(`{"harness":"claude","session":"s1","key":"oversire-1068","cwd":"/x/.wt/oversire-1068/cli"}`)
	if code != http.StatusOK || a.Verdict != pace.PaceGo || a.Slow || a.Account != pace.GLM || a.UsedPercent != 52 || a.LinePercent != st.Line || a.ReservePercent != 20 ||
		a.WakeBy != pace.WakeByDaemon || a.Registered == nil || *a.Registered != (pace.PaceRegistration{Key: "OVERSIRE-1068", Harness: "claude", Session: "s1", Kind: "session"}) {
		t.Fatalf("%d %+v", code, a)
	}
	if _, a := post(`{"harness":"claude","session":"s1"}`); a.Registered != nil {
		t.Fatalf("a second call is not a registration: %+v", a)
	}
	r.SetUse(76)
	if code, a := post(`{"harness":"claude","session":"s1"}`); code != http.StatusOK || a.Verdict != pace.PaceGo || !a.Slow || a.Until != nil {
		t.Fatalf("slow: %d %+v", code, a)
	}
	st = r.SetUse(80)
	if code, a := post(`{"harness":"claude","session":"s1"}`); code != http.StatusOK || a.Verdict != pace.PacePark || a.Until == nil || !a.Until.Equal(*st.WakeAt) {
		t.Fatalf("park: %d %+v", code, a)
	}
	// An account that the model does not know gives go with a note, also with --account.
	for _, body := range []string{`{"harness":"claude","session":"s9"}`, `{"harness":"claude","session":"s1","account":"codex-4b8d0e6f1a2c9e7d5b31"}`} {
		if code, a := post(body); code != http.StatusOK || a.Verdict != pace.PaceGo || a.Note != "The account of this session is not known. It is not paced." {
			t.Fatalf("%s: %d %+v", body, code, a)
		}
	}
	if code, a := post(`{"cwd":"/x"}`); code != http.StatusBadRequest || a.Verdict != "" {
		t.Fatalf("no session id: %d %+v", code, a)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/pace/gate", bytes.NewReader([]byte("{bad"))))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad json") {
		t.Fatalf("bad body: %d %s", w.Code, w.Body)
	}
}

func TestWaitRoute(t *testing.T) {
	r := pace.NewWakeRig(t)
	routes := server.PaceWaitRoutes(r.Waker())
	if len(routes) != 1 || routes[0].Pattern != "GET /v1/pace/wait" || routes[0].Access != server.LoopbackOnly {
		t.Fatalf("routes %+v", routes)
	}
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.Pattern, rt.Handle)
	}
	get := func(query string) (*httptest.ResponseRecorder, pace.PaceWakeAnswer) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/pace/wait?"+query, nil))
		var a pace.PaceWakeAnswer
		_ = json.Unmarshal(w.Body.Bytes(), &a)
		return w, a
	}
	// The max is above 0 and at most 25 s.
	for _, q := range []string{"max=0s", "max=26s", "max=soon"} {
		if w, _ := get(q); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	// A conductor with no account and no parked subagent goes at once: the call does not wait.
	w, a := get("max=25s&session=s1")
	if w.Code != http.StatusOK || a.Verdict != pace.PaceGo || len(a.Accounts) != 0 || len(a.Continue) != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w, _ := get(""); w.Code != http.StatusOK {
		t.Fatalf("no max: %d %s", w.Code, w.Body)
	}
}
