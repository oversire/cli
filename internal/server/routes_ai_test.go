package server_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/adapter/aiapi"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
)

// aiCLIs is the agent-wire seam of a machine with a login of each CLI. No test of these routes starts one.
type aiCLIs struct{ ai.Starter }

func (aiCLIs) Detect(_ context.Context, h agentwire.Harness) (agentwire.Detection, error) {
	return agentwire.Detection{Harness: h, Version: "2.1.0", Supported: true, Ready: true, Auth: agentwire.AuthOK}, nil
}

func (aiCLIs) InvalidateDetect(agentwire.Harness) {}

type noSpend struct{}

func (noSpend) AddSpend(context.Context, ai.Spend) error { return nil }

func TestAIActions(t *testing.T) {
	var calls atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"OK"}}]}`)
	}))
	defer service.Close()
	dir := t.TempDir()
	book, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: &rows{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := book.Edit(context.Background(), person, settings.Engine, func(m map[string]any) error {
		maps.Copy(m, map[string]any{"enabled": true, "engine": "apiKey", "format": "openai", "baseURL": service.URL + "/v1", "model": "m"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	client := ai.New(ai.Options{Path: filepath.Join(dir, "ai.json"), Settings: book,
		Vault: secret.NewKeychain(nil, "", "oversire.ai", filepath.Join(dir, "secrets"), noLook),
		Key:   aiapi.New(service.Client()), Start: aiCLIs{}, Usage: noSpend{}, Machine: func() string { return "mbp" }, Now: time.Now,
		Log: slog.New(slog.DiscardHandler)})
	if err := client.SetKey(context.Background(), ai.AIKeySet{Key: "test-key-0001"}); err != nil {
		t.Fatal(err)
	}
	actions := map[string]server.Action{}
	for _, a := range server.AIActions(client) {
		actions[a.ID] = a
	}
	// The action table refuses an agent, so an agent does not send the key.
	if !actions["ai.test"].HumanOnly {
		t.Fatal("an agent can test the AI")
	}
	routes := server.AIRoutes(client, func() string { return "mbp" })
	if routes[0].Access != server.HostOnly {
		t.Fatal("the key route is open to other machines")
	}
	for _, tc := range []struct {
		name, action, body string
		agent              bool
		code               int // of the key route; 0 runs the action
		want               string
	}{
		{name: "status", action: "ai.status", want: `"keyPrint"`},
		{name: "clis", action: "ai.clis",
			want: `"harness":"codex","name":"Codex","version":"2.1.0","supported":true,"ready":true,"login":"ok","detail":"codex cannot run with its tools off.`},
		{name: "test", action: "ai.test", want: "The Test passed in"},
		{name: "half a pair", body: `{"key":"new-key-0002","format":"openai"}`, code: 400, want: "not valid"},
		{name: "key of an agent", body: `{"key":"new-key-0002"}`, agent: true, code: 403, want: "An agent cannot set the AI key."},
		{name: "new key", body: `{"key":"new-key-0002"}`, code: 204},
		{name: "delete the key", body: `{"key":""}`, code: 204},
		{name: "status with no key", action: "ai.status", want: "No API key is set."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out string
			if tc.code == 0 {
				got, err := actions[tc.action].Run(context.Background(), server.Call{Who: person, Args: json.RawMessage(`{}`)})
				b, _ := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				out = string(b)
			} else {
				var header []string
				if tc.agent {
					header = []string{app.AgentHeader, "claude s1"}
				}
				w := callRoutes(routes, loopback, "PUT", "/v1/ai/key", tc.body, header...)
				if w.Code != tc.code {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
				out = w.Body.String()
			}
			if !strings.Contains(out, tc.want) || strings.Contains(out, "-key-000") {
				t.Fatal(out)
			}
		})
	}
	if calls.Load() != 1 {
		t.Fatalf("%d calls of the AI service", calls.Load())
	}
}
