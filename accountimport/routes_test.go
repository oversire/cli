package accountimport

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func call2(t *testing.T, scripts map[string]string, agentHeader string, body wire.AgentAccountImportRequest) (*httptest.ResponseRecorder, *fakeHome) {
	t.Helper()
	home := bin(t, scripts)
	h := &fakeHome{}
	r := NewRoutes(h)
	r.dir = func() (string, error) { return home, nil }
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/v1/agent-accounts/import", strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	if agentHeader != "" {
		req.Header.Set(server.AgentHeader, agentHeader)
	}
	w := httptest.NewRecorder()
	r.handle(w, req.WithContext(context.Background()))
	return w, h
}

func TestImportRouteHumanOnly(t *testing.T) {
	w, h := call2(t, map[string]string{"claude-btd": oauthScript}, "claude/s1", wire.AgentAccountImportRequest{})
	if w.Code != http.StatusForbidden || len(h.paths()) != 0 {
		t.Fatalf("code %d calls %v", w.Code, h.paths())
	}
	w, h = call2(t, map[string]string{"claude-btd": oauthScript}, "", wire.AgentAccountImportRequest{})
	var res wire.AgentAccountImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != 200 || len(res.Accounts) != 1 || len(h.paths()) != 2 {
		t.Fatalf("code %d body %s calls %v", w.Code, w.Body.String(), h.paths())
	}
	if strings.Contains(w.Body.String(), fakeToken) {
		t.Error("the answer holds a value")
	}
}

func TestImportRouteDryRunForAgent(t *testing.T) {
	w, h := call2(t, map[string]string{"claude-btd": oauthScript}, "claude/s1", wire.AgentAccountImportRequest{DryRun: true})
	var res wire.AgentAccountImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != 200 {
		t.Fatalf("code %d body %s", w.Code, w.Body.String())
	}
	if len(res.Plan.Scripts) != 1 || res.Accounts == nil || res.Failed == nil || len(h.paths()) != 0 || strings.Contains(w.Body.String(), fakeToken) {
		t.Fatalf("result %+v calls %v", res, h.paths())
	}
}
