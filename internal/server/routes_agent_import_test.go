package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/accountimport"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/server"
)

const (
	fakeToken   = "fake-oauth-token-QQ7788"
	oauthScript = "#!/bin/sh\nexport CLAUDE_CODE_OAUTH_TOKEN='" + fakeToken + "'\nexec claude \"$@\"\n"
)

// changes keeps the calls of the import that change a record.
type changes []string

func (f *changes) Do(_ context.Context, method, path string, _, _ any) error {
	switch {
	case method != http.MethodGet:
		*f = append(*f, method+" "+path)
		return nil
	case path == "/v1/agents" || path == "/v1/agent-accounts":
		return nil
	}
	return &accountimport.Error{Status: http.StatusNotFound, Msg: "none"}
}

// runImport sends an import request on a machine with one wrapper script.
func runImport(t *testing.T, agentHeader string, in agentdef.AgentAccountImportRequest) (int, []byte, changes) {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude-btd"), []byte(oauthScript), 0o755); err != nil {
		t.Fatal(err)
	}
	var calls changes
	imp := accountimport.NewImporter(&calls, func() (string, error) { return home, nil }, noLook)
	body, _ := json.Marshal(in)
	var header []string
	if agentHeader != "" {
		header = []string{app.AgentHeader, agentHeader}
	}
	w := callRoutes(server.AgentImportRoutes(imp), loopback, "POST", "/v1/agent-accounts/import", string(body), header...)
	return w.Code, w.Body.Bytes(), calls
}

func TestImportRouteHumanOnly(t *testing.T) {
	code, _, calls := runImport(t, "claude/s1", agentdef.AgentAccountImportRequest{})
	if code != http.StatusForbidden || len(calls) != 0 {
		t.Fatalf("code %d calls %v", code, calls)
	}
	code, body, calls := runImport(t, "", agentdef.AgentAccountImportRequest{})
	var res agentdef.AgentAccountImportResult
	if err := json.Unmarshal(body, &res); err != nil || code != 200 || len(res.Accounts) != 1 || len(calls) != 2 {
		t.Fatalf("code %d body %s calls %v", code, body, calls)
	}
	if strings.Contains(string(body), fakeToken) {
		t.Error("the answer holds a value")
	}
}

func TestImportRouteDryRunForAgent(t *testing.T) {
	code, body, calls := runImport(t, "claude/s1", agentdef.AgentAccountImportRequest{DryRun: true})
	var res agentdef.AgentAccountImportResult
	if err := json.Unmarshal(body, &res); err != nil || code != 200 {
		t.Fatalf("code %d body %s", code, body)
	}
	if len(res.Plan.Scripts) != 1 || res.Accounts == nil || res.Failed == nil || len(calls) != 0 || strings.Contains(string(body), fakeToken) {
		t.Fatalf("result %+v calls %v", res, calls)
	}
}

func TestLoopHomeError(t *testing.T) {
	h := server.NewLoopHome(func() string { return "" })
	var e *accountimport.Error
	if err := h.Do(context.Background(), "GET", "/x", nil, nil); !errors.As(err, &e) || e.Status != 503 {
		t.Errorf("err %v", err)
	}
}
