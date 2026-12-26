package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify/alerts"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

// memCreds is the config and the secret store in memory.
type memCreds struct {
	hub, device, token string
	saves              int
}

func (m *memCreds) Load(context.Context) (string, string, string, bool) {
	return m.hub, m.device, m.token, m.device != ""
}

func (m *memCreds) Save(_ context.Context, hub string, r vendors.PairResult) error {
	m.hub, m.device, m.token = hub, r.DeviceID, r.Token
	m.saves++
	return nil
}

func fakeHubPair(t *testing.T, role string, status int) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pair" {
			http.NotFound(w, r)
			return
		}
		calls++
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_ = json.NewEncoder(w).Encode(vendors.PairResult{Token: "r-token", DeviceID: "4C5D6E7F8091A2B3", Role: role, Account: "acc", HookRoute: "h"})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// alertGroup is the group of mba, mbp and mini.
type alertGroup struct{ home string }

func (g *alertGroup) Self() fleet.GroupMember { return fleet.GroupMember{Machine: "mbp"} }
func (g *alertGroup) Info() (id, home string) { return "g1", g.home }

// homeReporter is the reporter of mbp, the home, with no credential.
func homeReporter(g *alertGroup) *alerts.Reporter {
	return alerts.NewReporter(alerts.ReporterConfig{Machine: "mbp", Book: alerts.NewBook(time.Now), Group: g, Log: slog.New(slog.DiscardHandler)})
}

func postLink(t *testing.T, routes []server.Route, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/v1/alerts/link", bytes.NewReader(b))
	w := httptest.NewRecorder()
	routes[0].Handle(w, req)
	return w
}

func TestLinkPairsTheHomeDaemon(t *testing.T) {
	r := homeReporter(&alertGroup{home: "mbp"})
	srv, calls := fakeHubPair(t, "reporter", http.StatusOK)
	creds := &memCreds{}
	routes := server.AlertRoutes(alerts.NewPairing(r, creds, hub.Pair, hub.NewReports))
	w := postLink(t, routes, alerts.AlertsLink{Hub: srv.URL + "/", Code: " 7KQ4-M2XP", Name: "mbp daemon"})
	var st alerts.DaemonAlerts
	if err := json.Unmarshal(w.Body.Bytes(), &st); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if st.State != alerts.AlertsReporting || st.Device != "4C5D6E7F8091A2B3" {
		t.Fatalf("status %+v", st)
	}
	if creds.token != "r-token" || creds.hub != srv.URL || creds.saves != 1 {
		t.Fatalf("creds %+v", creds)
	}
	// A paired daemon does not use the code again.
	if w := postLink(t, routes, alerts.AlertsLink{Hub: srv.URL, Code: "AAAA-BBBB", Name: "mbp daemon"}); w.Code != http.StatusOK || *calls != 1 || creds.saves != 1 {
		t.Fatalf("%d %s, %d calls", w.Code, w.Body, *calls)
	}
}

func TestLinkRefusesAMember(t *testing.T) {
	r := homeReporter(&alertGroup{home: "mini"})
	srv, calls := fakeHubPair(t, "reporter", http.StatusOK)
	routes := server.AlertRoutes(alerts.NewPairing(r, &memCreds{}, hub.Pair, hub.NewReports))
	w := postLink(t, routes, alerts.AlertsLink{Hub: srv.URL, Code: "7KQ4-M2XP", Name: "mba daemon"})
	if w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte("not home: mini")) || *calls != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestLinkAnswers502WhenTheHubRefusesTheCode(t *testing.T) {
	r := homeReporter(&alertGroup{home: "mbp"})
	srv, _ := fakeHubPair(t, "reporter", http.StatusUnauthorized)
	routes := server.AlertRoutes(alerts.NewPairing(r, &memCreds{}, hub.Pair, hub.NewReports))
	if w := postLink(t, routes, alerts.AlertsLink{Hub: srv.URL, Code: "7KQ4-M2XP", Name: "x"}); w.Code != http.StatusBadGateway {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := postLink(t, routes, map[string]string{"hub": srv.URL, "code": "c", "name": "x", "extra": "1"}); w.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var pe *alerts.PairError
	_, err := alerts.NewPairing(r, &memCreds{}, func(context.Context, string, string, string) (vendors.PairResult, error) {
		return vendors.PairResult{Token: "t", DeviceID: "D", Role: vendors.DeviceRoleClient}, nil
	}, hub.NewReports).Link(context.Background(), alerts.AlertsLink{Hub: "h", Code: "c", Name: "n"})
	if !errors.As(err, &pe) {
		t.Fatal(err)
	}
}

func TestMemberSessions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" || r.Header.Get("Authorization") != "Bearer member-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(session.DaemonSessionsPage{Sessions: []session.DaemonSession{{ID: "x1", Key: "work:OVERSIRE-835"}}})
	}))
	t.Cleanup(srv.Close)
	got, err := server.MemberSessions(t.Context(), srv.URL, "member-token")
	if err != nil || len(got) != 1 || got[0].ID != "x1" || got[0].Key != "work:OVERSIRE-835" {
		t.Fatal(got, err)
	}
	if _, err := server.MemberSessions(t.Context(), srv.URL, "other-token"); err == nil {
		t.Fatal("a refused token gives a list")
	}
	srv.Close()
	if _, err := server.MemberSessions(t.Context(), srv.URL, "member-token"); err == nil {
		t.Fatal("an unreachable member gives a list")
	}
}
