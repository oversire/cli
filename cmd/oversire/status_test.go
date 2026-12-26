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
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
)

func TestStatusShowsHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"uptime":3700,"sources":{"hooks":"live","orca":"failed: no socket","hub":"off"}}`))
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	c, out, _ := testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.status(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if want := "health:    hooks live, orca failed: no socket, hub off (up 1h1m40s)\n"; !strings.Contains(out.String(), want) {
		t.Fatalf("%q", out)
	}
	out.Reset()
	if err := c.status(context.Background(), []string{"--json"}); err != nil {
		t.Fatal(err)
	}
	var r statusReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Health == nil || r.Health.Sources.Orca != "failed: no socket" {
		t.Fatalf("%v %s", err, out)
	}
}

func TestStatusServe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(notify.DaemonInfo{Machine: "mbp", Group: "g1", Home: "mba",
			Listen: fleet.DaemonListen{Loopback: "127.0.0.1:7690", Tailscale: "100.97.81.23:7690"}})
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	c, out, _ := testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.status(context.Background(), []string{"--json"}); err != nil {
		t.Fatal(err)
	}
	var r statusReport
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	want := serveStatus{Loopback: "127.0.0.1:7690", Tailscale: "100.97.81.23:7690", Group: "g1", Home: "mba"}
	if r.Serve != want {
		t.Fatalf("%+v", r.Serve)
	}
}

func TestStatusShowsTheUpdateFix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(notify.DaemonInfo{Machine: "mini", Listen: fleet.DaemonListen{Loopback: "127.0.0.1:7690"},
			Update: &fleet.UpdateStatus{Latest: "0.3.53", Error: "update: no write access to /usr/local/bin", Fix: fleet.UpdateFixMove}})
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	c, out, _ := testCLI(t, "")
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.status(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"update:    failed: update: no write access", "fix:       open OverSire, or run: oversire update (it moves the binary to ~/.local/bin)\n"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("want %q in %q", want, out)
		}
	}
}
