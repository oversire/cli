package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/hooks"
)

// hookRoutes gives the hook routes over an empty home and the config folder dir, by method. suffix picks the path.
func hookRoutes(t *testing.T, dir, suffix string) map[string]server.Route {
	t.Helper()
	home := t.TempDir()
	// The hooks call an executable file, else their state is outdated.
	exe := filepath.Join(home, "oversire")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	routes := map[string]server.Route{}
	for _, r := range server.HookRoutes(hooks.NewInstaller(home, exe), hooks.NewSettings(config.Paths{Dir: dir})) {
		if r.Access != server.LoopbackOnly {
			t.Fatalf("%s is not loopback only", r.Pattern)
		}
		if strings.HasSuffix(r.Pattern, suffix) {
			routes[strings.Fields(r.Pattern)[0]] = r
		}
	}
	return routes
}

func TestHookInstallRoutes(t *testing.T) {
	routes := hookRoutes(t, t.TempDir(), "/install")
	call := func(method, body string) (int, []session.HarnessHooks) {
		w := httptest.NewRecorder()
		routes[method].Handle(w, httptest.NewRequest(method, "/v1/hooks/install", strings.NewReader(body)))
		var st []session.HarnessHooks
		_ = json.Unmarshal(w.Body.Bytes(), &st)
		return w.Code, st
	}
	if code, st := call("GET", ""); code != http.StatusOK || st[0].Hooks != session.HooksMissing {
		t.Fatalf("get: %d %+v", code, st)
	}
	if code, st := call("POST", `{"harnesses":["claude"]}`); code != http.StatusOK || st[0].Hooks != session.HooksInstalled || st[1].Hooks != session.HooksMissing {
		t.Fatalf("post: %d %+v", code, st)
	}
	if code, _ := call("POST", `{"harnesses":["cursor"]}`); code != http.StatusBadRequest {
		t.Fatalf("unknown harness: %d", code)
	}
	if code, st := call("DELETE", `{"harnesses":["claude"]}`); code != http.StatusOK || st[0].Hooks != session.HooksMissing {
		t.Fatalf("delete: %d %+v", code, st)
	}
}

func TestHookSettingsRoutes(t *testing.T) {
	dir := t.TempDir()
	routes := hookRoutes(t, dir, "/settings")
	if len(routes) != 2 {
		t.Fatalf("routes %v", routes)
	}
	call := func(method, body string) (int, session.HookSettings) {
		w := httptest.NewRecorder()
		routes[method].Handle(w, httptest.NewRequest(method, "/v1/hooks/settings", strings.NewReader(body)))
		var v session.HookSettings
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return w.Code, v
	}
	if code, v := call("GET", ""); code != http.StatusOK || !v.CIRedirect {
		t.Fatalf("empty config: %d %+v", code, v)
	}
	if code, v := call("PUT", `{"ciRedirect":false}`); code != http.StatusOK || v.CIRedirect {
		t.Fatalf("put: %d %+v", code, v)
	}
	if code, v := call("GET", ""); code != http.StatusOK || v.CIRedirect {
		t.Fatalf("get after put: %d %+v", code, v)
	}
	cfg, _, _ := config.Paths{Dir: dir}.LoadConfig()
	if cfg.CIRedirect() || cfg.Hooks == nil {
		t.Fatalf("config %+v", cfg)
	}
	for _, body := range []string{`{`, `{}`, `{"ciRedirect":1}`, `{"ciRedirect":true,"x":1}`} {
		if code, _ := call("PUT", body); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", body, code)
		}
	}
	if _, v := call("GET", ""); v.CIRedirect {
		t.Fatal("a bad body changed the setting")
	}
	// verifyRedirect: a missing field keeps the value.
	if code, _ := call("PUT", `{"ciRedirect":false,"verifyRedirect":false}`); code != http.StatusOK {
		t.Fatalf("put verifyRedirect: %d", code)
	}
	if code, v := call("PUT", `{"ciRedirect":true}`); code != http.StatusOK || !v.CIRedirect || v.VerifyRedirect == nil || *v.VerifyRedirect {
		t.Fatalf("a missing verifyRedirect must keep the value: %d %+v", code, v)
	}
}
