package pace

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// routesGroup is a Group with a fixed roster.
type routesGroup struct {
	g  *wire.Group
	me string
}

func (f routesGroup) Snapshot() (wire.Group, bool) {
	if f.g == nil {
		return wire.Group{}, false
	}
	return *f.g, true
}

func (f routesGroup) Self() wire.GroupMember { return wire.GroupMember{Machine: f.me} }

func (f routesGroup) MemberEndpoint(string) (string, string, bool) { return "", "", false }

var (
	loopback = server.Caller{Loopback: true}
	appMBP   = server.Caller{DeviceID: "d-app", Kind: string(wire.DeviceApp), Machine: "mbp"}
	daemonOf = func(m string) server.Caller {
		return server.Caller{DeviceID: "d-" + m, Kind: string(wire.DeviceDaemon), Machine: m}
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

func settingsBody(t *testing.T, s wire.PaceSettings) []byte {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decodePage(t *testing.T, body []byte) wire.PacePage {
	t.Helper()
	var p wire.PacePage
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("page %s: %v", body, err)
	}
	return p
}

// routesRig is a rig with two accounts: glm ahead and codex unread, and the routes of home mini.
func routesRig(t *testing.T, g routesGroup) (*rig, *Routes) {
	t.Helper()
	r := newRig(t)
	r.acc.page.Accounts = []wire.AgentAccount{
		acct(glm, limits(false, win(300, 45, 193))),
		{ID: "codex-4b8d0e6f1a2c9e7d5b31", Harness: "codex", Plan: "plus", Machines: []string{"mbp"}, ReadAt: t0, Source: wire.AgentSourceProbe,
			Error: &wire.AgentAccountError{Code: wire.AccountErrUnsupported}},
	}
	return r, NewRoutes(r.book, r.settings, g, r.ev, func() time.Time { return t0 })
}

func TestPaceRoutesFilterByAccount(t *testing.T) {
	_, rt := routesRig(t, routesGroup{})
	w := call(rt, loopback, "GET", "/v1/pace", nil)
	p := decodePage(t, w.Body.Bytes())
	if w.Code != http.StatusOK || p.Home != "mini" || !p.At.Equal(t0) || len(p.Accounts) != 2 ||
		p.Accounts[0].Account != glm || p.Accounts[0].State != wire.PaceAhead || p.Accounts[1].State != wire.PaceUnread ||
		!reflect.DeepEqual(p.Settings, wire.DefaultPaceSettings()) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	w = call(rt, loopback, "GET", "/v1/pace?account="+glm, nil)
	if p := decodePage(t, w.Body.Bytes()); w.Code != http.StatusOK || len(p.Accounts) != 1 || p.Accounts[0].Account != glm {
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
	s := r.settings.Get()
	s.On = false
	w := call(rt, loopback, "PUT", "/v1/pace/settings?by=cli", settingsBody(t, s))
	var out wire.PaceSettings
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || err != nil || out.Revision != 1 || out.On || out.UpdatedBy != "cli@mini" {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
	rows := r.ev.take()
	var p struct {
		Section string
		Keys    []string
		From    string
	}
	if len(rows) != 1 || rows[0].Kind != wire.KindSettingsChanged || rows[0].ActorType != wire.ActorHuman || rows[0].Via != "cli" ||
		rows[0].ID != "pace:mini:settings:1" || rows[0].Summary != "Pacing settings changed from mini" {
		t.Fatalf("rows %+v", rows)
	}
	if json.Unmarshal(rows[0].Payload, &p) != nil || p.Section != "pace" || len(p.Keys) != 1 || p.Keys[0] != "on" || p.From != "mini" {
		t.Fatalf("payload %s", rows[0].Payload)
	}
	// A PUT with no change writes no row. An app on another Mac signs with its machine.
	w = call(rt, appMBP, "PUT", "/v1/pace/settings", settingsBody(t, out))
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != http.StatusOK || out.UpdatedBy != "app@mbp" || len(r.ev.take()) != 0 {
		t.Fatalf("%d %s %v", w.Code, w.Body, err)
	}
	// A change of the settings of one account names the key accounts.
	out.Accounts = []wire.PaceAccountSetting{{Account: glm, Off: true}}
	call(rt, appMBP, "PUT", "/v1/pace/settings", settingsBody(t, out))
	if rows = r.ev.take(); len(rows) != 1 || json.Unmarshal(rows[0].Payload, &p) != nil || len(p.Keys) != 1 || p.Keys[0] != "accounts" || p.From != "mbp" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestPaceSettingsRouteRefusesADaemon(t *testing.T) {
	r, rt := routesRig(t, routesGroup{})
	s := r.settings.Get()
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
	s = r.settings.Get()
	if w := call(rt, loopback, "PUT", "/v1/pace/settings", settingsBody(t, s)); w.Code != http.StatusOK {
		t.Fatalf("first put: %d %s", w.Code, w.Body)
	}
	w := call(rt, loopback, "PUT", "/v1/pace/settings", settingsBody(t, s))
	var body struct {
		Error   string
		Current wire.PaceSettings
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusConflict || err != nil || body.Error == "" || body.Current.Revision != 1 {
		t.Fatalf("stale: %d %s %v", w.Code, w.Body, err)
	}
}

func TestPaceRoutesOnAMemberAnswer409(t *testing.T) {
	r, rt := routesRig(t, routesGroup{g: &wire.Group{Home: "mini"}, me: "mbp"})
	for _, c := range []struct{ method, path string }{{"GET", "/v1/pace"}, {"PUT", "/v1/pace/settings"}} {
		body := []byte(nil)
		if c.method == "PUT" {
			body = settingsBody(t, wire.DefaultPaceSettings())
		}
		if w := call(rt, loopback, c.method, c.path, body); w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != `{"error":"mini is home","home":"mini"}` {
			t.Fatalf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	// On a member the book does nothing.
	if page := r.book.Page(""); len(page.Accounts) != 0 || len(r.ev.take()) != 0 {
		t.Fatalf("page %+v", page)
	}
}
