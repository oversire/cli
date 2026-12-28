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
	"github.com/oversire/cli/internal/notify/alerts"
)

// fakeLinkDaemon answers POST /v1/alerts/link on the port of the config.
func fakeLinkDaemon(t *testing.T, c *cli, cfg config.Config, got *alerts.AlertsLink) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/alerts/link" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(got)
		_ = json.NewEncoder(w).Encode(alerts.DaemonAlerts{State: alerts.AlertsReporting, Device: "DEV1"})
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
	var link alerts.AlertsLink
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
	var link alerts.AlertsLink
	fakeLinkDaemon(t, c, config.Config{Roles: []string{config.RoleServe}}, &link)
	if err := c.pair(context.Background(), []string{"ABCD-1234", "--hub", srv.URL}); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := c.paths.LoadConfig()
	if !cfg.Has(config.RoleRunner) || link.Code != "" {
		t.Fatalf("config %#v, link %+v", cfg, link)
	}
}
