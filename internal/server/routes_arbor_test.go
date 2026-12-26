package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/arbor/hub"

	"github.com/oversire/cli/internal/code/arbor"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

// otherArbor is a hub of another owner.
type otherArbor struct{ healthErr error }

func (*otherArbor) Find(context.Context) (hub.Info, error) {
	return hub.Info{PID: 7712, Owner: "arbor", Version: "0.3.0", URLs: []string{"http://127.0.0.1:7691"}}, nil
}

func (o *otherArbor) Health(context.Context, hub.Info) (hub.Health, error) {
	return hub.Health{Kind: "hub"}, o.healthErr
}

func (*otherArbor) Workspaces(context.Context, hub.Info) ([]hub.Workspace, error) { return nil, nil }

func (*otherArbor) AddWorkspace(context.Context, hub.Info, string) (hub.Added, error) {
	return hub.Added{}, nil
}

type arborRows struct{ rows []event.Draft }

func (a *arborRows) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	a.rows = append(a.rows, d)
}

func TestArborRoutes(t *testing.T) {
	paths := config.Paths{Dir: t.TempDir()}
	client, rows := &otherArbor{}, &arborRows{}
	k := arbor.NewKeeper(arbor.Options{Paths: paths, Machine: "mbp", Rows: rows,
		NewClient: func(string) (arbor.Client, error) { return client, nil }})
	routes := map[string]server.Route{}
	for _, r := range server.ArborRoutes(k) {
		routes[r.Pattern] = r
	}
	if r, ok := routes["GET /v1/arbor"]; !ok || r.Access != server.Member {
		t.Fatalf("GET /v1/arbor: %+v", r)
	}
	for _, pattern := range []string{"PUT /v1/arbor/settings", "POST /v1/arbor/sync"} {
		if r, ok := routes[pattern]; !ok || r.Access != server.LoopbackOnly {
			t.Fatalf("%s: %+v", pattern, r)
		}
	}
	call := func(pattern, body string) *httptest.ResponseRecorder {
		method, path, _ := strings.Cut(pattern, " ")
		rec := httptest.NewRecorder()
		routes[pattern].Handle(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	if rec := call("GET /v1/arbor", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET status %d: %s", rec.Code, rec.Body)
	}

	// PUT changes the value: one row. A second PUT with the same value: no row.
	for range 2 {
		if rec := call("PUT /v1/arbor/settings", `{"enabled":false,"via":"cli"}`); rec.Code != http.StatusOK {
			t.Fatalf("PUT status %d: %s", rec.Code, rec.Body)
		}
	}
	if len(rows.rows) != 1 || rows.rows[0].Kind != settings.KindSettingsChanged || rows.rows[0].ActorType != event.ActorHuman || rows.rows[0].Via != "cli" {
		t.Fatalf("settings rows = %+v", rows.rows)
	}
	var p map[string]any
	if err := json.Unmarshal(rows.rows[0].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if keys, _ := p["keys"].([]any); p["section"] != "arbor" || p["from"] != "mbp" || len(keys) != 1 || keys[0] != "enabled" {
		t.Fatalf("payload = %v", p)
	}

	// POST sync answers the state.
	on := true
	if err := paths.SaveConfig(config.Config{Arbor: &config.ArborConfig{Enabled: &on}}); err != nil {
		t.Fatal(err)
	}
	rec := call("POST /v1/arbor/sync", "")
	var st arbor.ArborState
	if err := json.Unmarshal(rec.Body.Bytes(), &st); rec.Code != http.StatusOK || err != nil || st.State != arbor.ArborRunning {
		t.Fatalf("sync: %d %s err %v", rec.Code, rec.Body, err)
	}

	// A failed pass gives 502 with the error text.
	client.healthErr = hub.ErrNoAnswer
	if rec := call("POST /v1/arbor/sync", ""); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "does not answer") {
		t.Fatalf("sync failure: %d %s", rec.Code, rec.Body)
	}
}
