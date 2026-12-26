package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/wire"
)

// memCreds is the config and the secret store in memory.
type memCreds struct {
	hub, device, token string
	saves              int
}

func (m *memCreds) Load(context.Context) (string, string, string, bool) {
	return m.hub, m.device, m.token, m.device != ""
}

func (m *memCreds) Save(_ context.Context, hub string, r wire.PairResult) error {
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
		json.NewEncoder(w).Encode(wire.PairResult{Token: "r-token", DeviceID: "4C5D6E7F8091A2B3", Role: role, Account: "acc", HookRoute: "h"})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func postLink(t *testing.T, routes *Routes, body any) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/v1/alerts/link", bytes.NewReader(b))
	w := httptest.NewRecorder()
	routes.Routes()[0].Handle(w, req)
	return w
}

func TestLinkPairsTheHomeDaemon(t *testing.T) {
	g := newRig(t)
	g.r.hub = nil
	srv, calls := fakeHubPair(t, "reporter", http.StatusOK)
	creds := &memCreds{}
	routes := NewRoutes(NewPairing(g.r, creds, hub.Pair))
	w := postLink(t, routes, wire.AlertsLink{Hub: srv.URL + "/", Code: " 7KQ4-M2XP", Name: "mbp daemon"})
	var st wire.DaemonAlerts
	if err := json.Unmarshal(w.Body.Bytes(), &st); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if st.State != wire.AlertsReporting || st.Device != "4C5D6E7F8091A2B3" {
		t.Fatalf("status %+v", st)
	}
	if creds.token != "r-token" || creds.hub != srv.URL || creds.saves != 1 {
		t.Fatalf("creds %+v", creds)
	}
	// A paired daemon does not use the code again.
	if w := postLink(t, routes, wire.AlertsLink{Hub: srv.URL, Code: "AAAA-BBBB", Name: "mbp daemon"}); w.Code != http.StatusOK || *calls != 1 || creds.saves != 1 {
		t.Fatalf("%d %s, %d calls", w.Code, w.Body, *calls)
	}
}

func TestLinkRefusesAMember(t *testing.T) {
	g := newRig(t)
	g.group.home = "mini"
	srv, calls := fakeHubPair(t, "reporter", http.StatusOK)
	routes := NewRoutes(NewPairing(g.r, &memCreds{}, hub.Pair))
	w := postLink(t, routes, wire.AlertsLink{Hub: srv.URL, Code: "7KQ4-M2XP", Name: "mba daemon"})
	if w.Code != http.StatusConflict || !bytes.Contains(w.Body.Bytes(), []byte("not home: mini")) || *calls != 0 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestLinkAnswers502WhenTheHubRefusesTheCode(t *testing.T) {
	g := newRig(t)
	g.r.hub = nil
	srv, _ := fakeHubPair(t, "reporter", http.StatusUnauthorized)
	routes := NewRoutes(NewPairing(g.r, &memCreds{}, hub.Pair))
	if w := postLink(t, routes, wire.AlertsLink{Hub: srv.URL, Code: "7KQ4-M2XP", Name: "x"}); w.Code != http.StatusBadGateway {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := postLink(t, routes, map[string]string{"hub": srv.URL, "code": "c", "name": "x", "extra": "1"}); w.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var pe *pairError
	_, err := NewPairing(g.r, &memCreds{}, func(context.Context, string, string, string) (wire.PairResult, error) {
		return wire.PairResult{Token: "t", DeviceID: "D", Role: wire.DeviceRoleClient}, nil
	}).Link(context.Background(), wire.AlertsLink{Hub: "h", Code: "c", Name: "n"})
	if !errors.As(err, &pe) {
		t.Fatal(err)
	}
}
