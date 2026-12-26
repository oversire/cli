package server_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/server"
)

type fakeLister struct {
	models map[agentwire.Harness][]agentwire.ModelInfo
	err    error
	calls  int
}

func (f *fakeLister) Models(_ context.Context, h agentwire.Harness, _ agentwire.ModelQuery) ([]agentwire.ModelInfo, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if m, ok := f.models[h]; ok {
		return m, nil
	}
	return nil, agentwire.ErrUnsupported
}

func getModels(t *testing.T, lister server.ModelLister, id string) (int, agentdef.AgentModels) {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range server.AgentModelRoutes(lister, slog.New(slog.DiscardHandler)) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/agents/"+id+"/models", nil))
	var out agentdef.AgentModels
	if rec.Code == http.StatusOK {
		if err := app.Decode(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out
}

func TestModels(t *testing.T) {
	l := &fakeLister{models: map[agentwire.Harness][]agentwire.ModelInfo{
		agentwire.Claude: {{ID: "default", Name: "Default", Default: true}, {ID: "claude-opus-5-5", Name: "Opus 5.5", Description: "1M"}},
	}}
	code, out := getModels(t, l, "claude")
	want := agentdef.AgentModels{Agent: "claude", Source: agentdef.ModelSourceWire, Models: []agentdef.AgentModel{
		{ID: "default", Name: "Default", IsDefault: true}, {ID: "claude-opus-5-5", Name: "Opus 5.5", Description: "1M"}}}
	if code != http.StatusOK || !reflect.DeepEqual(out, want) {
		t.Fatalf("claude %d %#v", code, out)
	}

	code, out = getModels(t, l, "gemini")
	if code != http.StatusOK || out.Source != agentdef.ModelSourceNone || len(out.Models) != 0 || out.Reason == "" {
		t.Fatalf("gemini %d %#v", code, out)
	}

	for _, agent := range []string{"nope", "fake", "native"} {
		if code, _ := getModels(t, l, agent); code != http.StatusNotFound {
			t.Fatalf("%s: %d", agent, code)
		}
	}

	l.err = errors.New("claude is not logged in")
	code, out = getModels(t, l, "claude")
	if code != http.StatusOK || out.Source != agentdef.ModelSourceNone || out.Reason != "claude is not logged in" || out.Models == nil {
		t.Fatalf("error %d %#v", code, out)
	}
}
