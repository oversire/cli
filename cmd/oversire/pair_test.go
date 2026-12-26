package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

func init() {
	internalRoute("POST /v1/alerts/link", "protocol: the app gives the home daemon a pairing code of the cloud")
}

// fakeLinkDaemon answers POST /v1/alerts/link on the port of the config.
func fakeLinkDaemon(t *testing.T, c *cli, cfg config.Config, got *wire.AlertsLink) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/alerts/link" {
			http.NotFound(w, r)
			return
		}
		json.NewDecoder(r.Body).Decode(got)
		json.NewEncoder(w).Encode(wire.DaemonAlerts{State: wire.AlertsReporting, Device: "DEV1"})
	}))
	t.Cleanup(srv.Close)
	off := false
	cfg.Serve = &config.ServeConfig{Port: srv.Listener.Addr().(*net.TCPAddr).Port, Tailscale: &off}
	if err := c.paths.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

func TestPairReporterCodeKeepsTheRoles(t *testing.T) {
	var body map[string]string
	srv := fakePair(t, "reporter", &body)
	c, out, _ := testCLI(t, "")
	var link wire.AlertsLink
	fakeLinkDaemon(t, c, config.Config{Roles: []string{config.RoleServe}, Name: "mbp"}, &link)
	if err := c.pair(context.Background(), []string{"ABCD-1234", "--hub", srv.URL, "--name", "mbp daemon"}); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := c.paths.LoadConfig()
	if cfg.Has(config.RoleRunner) || !cfg.Has(config.RoleServe) || cfg.Device != "DEV1" || cfg.Hub != srv.URL || cfg.Name != "mbp" {
		t.Fatalf("config %#v", cfg)
	}
	if tok, _ := c.secrets.Get(context.Background(), "DEV1"); tok != "abc123" {
		t.Fatal(tok)
	}
	if link.Hub != srv.URL || link.Code != "abcd-1234" || link.Name != "mbp daemon" {
		t.Fatalf("link %+v", link)
	}
	if !strings.Contains(out.String(), "Alerts: reporting") {
		t.Fatal(out.String())
	}
}

func TestPairRunnerCodeAddsTheRunnerRole(t *testing.T) {
	var body map[string]string
	srv := fakePair(t, "runner", &body)
	c, _, _ := testCLI(t, "")
	var link wire.AlertsLink
	fakeLinkDaemon(t, c, config.Config{Roles: []string{config.RoleServe}}, &link)
	if err := c.pair(context.Background(), []string{"ABCD-1234", "--hub", srv.URL}); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := c.paths.LoadConfig()
	if !cfg.Has(config.RoleRunner) || link.Code != "" {
		t.Fatalf("config %#v, link %+v", cfg, link)
	}
}

func TestHubCredentialsKeepTheRoles(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Name: "mbp", MaxSessions: 3})
	creds := hubCredentials{c}
	if _, _, _, ok := creds.Load(context.Background()); ok {
		t.Fatal("an unpaired daemon has a credential")
	}
	if err := creds.Save(context.Background(), "https://hub", wire.PairResult{Token: "t1", DeviceID: "DEV2", Role: "reporter"}); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := c.paths.LoadConfig()
	if cfg.Has(config.RoleRunner) || cfg.Name != "mbp" || cfg.MaxSessions != 3 || cfg.Device != "DEV2" || cfg.Hub != "https://hub" {
		t.Fatalf("config %#v", cfg)
	}
	hub, device, token, ok := creds.Load(context.Background())
	if !ok || hub != "https://hub" || device != "DEV2" || token != "t1" {
		t.Fatal(hub, device, token, ok)
	}
}
