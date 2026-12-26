package agentaccount

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/settings"

	"github.com/oversire/cli/server"
)

func samLee() string { return "Sam Lee" }

func decodePage(t *testing.T, body []byte) agent.AgentAccountsPage {
	t.Helper()
	var p agent.AgentAccountsPage
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("page %s: %v", body, err)
	}
	return p
}

func TestListOnHome(t *testing.T) {
	tl := newTestLedger(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, samLee)
	w := call(rt, loopback, "GET", "/v1/agent-accounts", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	p := decodePage(t, w.Body.Bytes())
	if p.Levels != agent.DefaultAgentLimitLevels || p.Home != "mini" || p.Accounts == nil || p.Acks == nil {
		t.Fatalf("page %+v", p)
	}
}

func TestListOnAMember(t *testing.T) {
	tl := newTestLedger(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mbp", "mini", "mbp"), nil, nil, samLee)
	for _, path := range []string{"/v1/agent-accounts", "/v1/agent-accounts?refresh=1"} {
		w := call(rt, appMBP, "GET", path, nil)
		if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != `{"error":"mini is home","home":"mini"}` {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestListWithoutAGroup(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mini", loginRow("mini", t0, fiveHour(20, nil)))
	rt := NewRoutes(nil, tl.Ledger, nil, routesGroup{me: "mini"}, nil, nil, samLee)
	w := call(rt, loopback, "GET", "/v1/agent-accounts", nil)
	if p := decodePage(t, w.Body.Bytes()); w.Code != http.StatusOK || len(p.Accounts) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestListWithACloudHome(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(20, nil)))
	g := roster("mini", "mbp", "mini", "mbp")
	g.g.Cloud = &fleet.GroupCloud{}
	rt := NewRoutes(nil, tl.Ledger, nil, g, nil, nil, samLee)
	w := call(rt, daemonOf("mini"), "GET", "/v1/agent-accounts", nil)
	if p := decodePage(t, w.Body.Bytes()); w.Code != http.StatusOK || len(p.Accounts) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestListRefresh(t *testing.T) {
	tl := newTestLedger(t)
	tb := newTestBook(t, oneClaude(account(claudeID, 40, time.Time{})), nil)
	rt := NewRoutes(tb.Book, tl.Ledger, nil, routesGroup{me: "mbp"}, nil, nil, samLee)
	if w := call(rt, loopback, "GET", "/v1/agent-accounts", nil); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if c := tb.logins.takeCalls(); len(c) != 0 {
		t.Fatalf("reads with no refresh: %v", c)
	}
	w := call(rt, loopback, "GET", "/v1/agent-accounts?refresh=1", nil)
	if c := tb.logins.takeCalls(); w.Code != http.StatusOK || len(c) != 1 {
		t.Fatalf("%d reads %v", w.Code, c)
	}
	if p := decodePage(t, w.Body.Bytes()); len(p.Accounts) != 1 || p.Accounts[0].ID != claudeID {
		t.Fatalf("page %s", w.Body)
	}
}

func TestAckRoute(t *testing.T) {
	tl, _ := twoWindows(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, samLee)
	body := `{"account":"` + acctID + `","window":"five_hour","via":"cli"}`
	w := call(rt, loopback, "POST", "/v1/agent-accounts/ack", []byte(body))
	var res agent.AgentAccountAckResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); w.Code != http.StatusOK || err != nil || len(res.Acks) != 1 || res.Acks[0].By != "Sam Lee" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rows := tl.rows()
	if len(rows) != 1 || rows[0].Kind != agent.KindLimitsAcknowledged || rows[0].Via != "cli" || rows[0].ActorType != event.ActorHuman {
		t.Fatalf("rows %+v", rows)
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
		if w := call(rt, loopback, "POST", "/v1/agent-accounts/ack", []byte(c.body)); w.Code != c.code {
			t.Fatalf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
	if w := call(rt, daemonOf("mbp"), "POST", "/v1/agent-accounts/ack", []byte(`{}`)); w.Code != http.StatusForbidden {
		t.Fatalf("daemon: %d %s", w.Code, w.Body)
	}
	member := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mbp", "mini", "mbp"), nil, nil, samLee)
	if w := call(member, loopback, "POST", "/v1/agent-accounts/ack", []byte(`{}`)); w.Code != http.StatusConflict {
		t.Fatalf("member: %d %s", w.Code, w.Body)
	}
}

func TestAckRouteByAnAgent(t *testing.T) {
	tl, _ := twoWindows(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, samLee)
	w := call(rt, loopback, "POST", "/v1/agent-accounts/ack", []byte(`{"via":"cli","agent":"claude/5b1e2c4d"}`))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if rows := tl.rows(); len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude/5b1e2c4d" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestActor(t *testing.T) {
	rt := NewRoutes(nil, nil, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, nil)
	withCaller := func(c server.Caller) *http.Request {
		r := httptest.NewRequest("POST", "/", nil)
		return r.WithContext(server.WithCaller(r.Context(), c))
	}
	if a := rt.actor(withCaller(loopback), "", ""); a.Type != event.ActorHuman || a.Name != "mini" || a.Via != "cli" || a.Machine != "mini" {
		t.Fatalf("loopback, no name: %+v", a)
	}
	rt.human = samLee
	if a := rt.actor(withCaller(appMBP), "", ""); a.Name != "Sam Lee" || a.Via != "app@mbp" || a.Machine != "mbp" {
		t.Fatalf("app: %+v", a)
	}
	if a := rt.actor(withCaller(appMBP), "app@mbp", "codex/77"); a.Type != event.ActorAgent || a.Name != "codex/77" {
		t.Fatalf("agent: %+v", a)
	}
}

func TestActorViaOfACLIClient(t *testing.T) {
	rt := NewRoutes(nil, nil, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, samLee)
	r := httptest.NewRequest("POST", "/", nil)
	cli := server.Caller{DeviceID: "D9", Name: "oversire CLI on mba", Kind: string(fleet.DeviceCLI), Machine: "mba"}
	r = r.WithContext(server.WithCaller(r.Context(), cli))
	if a := rt.actor(r, "", "claude/5b1e"); a.Type != event.ActorAgent || a.Via != "cli@mba" || a.Machine != "mba" {
		t.Fatalf("agent: %+v", a)
	}
	if a := rt.actor(r, "", ""); a.Type != event.ActorHuman || a.Via != "cli@mba" || a.Name != "Sam Lee" {
		t.Fatalf("person: %+v", a)
	}
}

func TestLevelsRoute(t *testing.T) {
	tl := newTestLedger(t)
	rt := NewRoutes(nil, tl.Ledger, nil, roster("mini", "mini", "mini", "mbp"), nil, nil, samLee)
	w := call(rt, appMBP, "PUT", "/v1/agent-accounts/levels", []byte(`{"warnAt":60,"highAt":85,"via":"app@mbp"}`))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"warnAt":60,"highAt":85}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	rows := tl.rows()
	if len(rows) != 1 || rows[0].Kind != settings.KindSettingsChanged || rows[0].Via != "app@mbp" || !strings.Contains(string(rows[0].Payload), `"from":"mbp"`) {
		t.Fatalf("rows %+v", rows)
	}
	if p := tl.Page(); p.Levels.WarnAt != 60 || p.Levels.HighAt != 85 {
		t.Fatalf("levels %+v", p.Levels)
	}
	req := httptest.NewRequest("PUT", "/v1/agent-accounts/levels", strings.NewReader(`{"warnAt":50,"highAt":85}`))
	req.Header.Set(server.AgentHeader, "claude/5b1e")
	rt.levels(httptest.NewRecorder(), req.WithContext(server.WithCaller(req.Context(), appMBP)))
	if rows := tl.rows(); len(rows) != 1 || rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude/5b1e" {
		t.Fatalf("rows of an agent %+v", rows)
	}
	if w := call(rt, appMBP, "PUT", "/v1/agent-accounts/levels", []byte(`{"warnAt":90,"highAt":70}`)); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Warn at") {
		t.Fatalf("bad levels: %d %s", w.Code, w.Body)
	}
	if w := call(rt, daemonOf("mbp"), "PUT", "/v1/agent-accounts/levels", []byte(`{"warnAt":60,"highAt":85}`)); w.Code != http.StatusForbidden {
		t.Fatalf("daemon: %d %s", w.Code, w.Body)
	}
}
