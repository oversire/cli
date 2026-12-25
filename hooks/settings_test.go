package hooks

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

func TestSettingsVerifyRedirectDefaultsOn(t *testing.T) {
	v, err := NewSettings(config.Paths{Dir: t.TempDir()}).Get()
	if err != nil || v.VerifyRedirect == nil || !*v.VerifyRedirect || !v.CIRedirect {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestSettingsSetKeepsVerifyRedirect(t *testing.T) {
	s := NewSettings(config.Paths{Dir: t.TempDir()})
	off := false
	if _, err := s.Set(wire.HookSettings{CIRedirect: true, VerifyRedirect: &off}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Set(wire.HookSettings{CIRedirect: false})
	if err != nil || v.VerifyRedirect == nil || *v.VerifyRedirect || v.CIRedirect {
		t.Fatalf("%+v %v", v, err)
	}
	if g, _ := s.Get(); g.VerifyRedirect == nil || *g.VerifyRedirect {
		t.Fatalf("stored %+v", g)
	}
}

func TestPutHookSettingsVerifyRedirect(t *testing.T) {
	dir := t.TempDir()
	var put func(http.ResponseWriter, *http.Request)
	for _, r := range NewInstaller("/h", testExe).WithFS(memFS{}).Routes(NewSettings(config.Paths{Dir: dir})) {
		if r.Pattern == "PUT /v1/hooks/settings" {
			put = r.Handle
		}
	}
	w := httptest.NewRecorder()
	put(w, httptest.NewRequest("PUT", "/v1/hooks/settings", strings.NewReader(`{"ciRedirect":false,"verifyRedirect":false}`)))
	cfg, _, _ := config.Paths{Dir: dir}.LoadConfig()
	if w.Code != http.StatusOK || cfg.CIRedirect() || cfg.VerifyRedirect() {
		t.Fatalf("%d %s %+v", w.Code, w.Body, cfg)
	}
	w = httptest.NewRecorder()
	put(w, httptest.NewRequest("PUT", "/v1/hooks/settings", strings.NewReader(`{"ciRedirect":true}`)))
	cfg, _, _ = config.Paths{Dir: dir}.LoadConfig()
	if !cfg.CIRedirect() || cfg.VerifyRedirect() {
		t.Fatalf("a missing verifyRedirect must keep the value: %+v", cfg)
	}
}

func TestSettingsRemoved(t *testing.T) {
	dir := t.TempDir()
	s := NewSettings(config.Paths{Dir: dir})
	if _, err := s.Set(wire.HookSettings{CIRedirect: false}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		harness string
		removed bool
		want    []string
	}{
		{"opencode", true, []string{"opencode"}},
		{"opencode", true, []string{"opencode"}},
		{"omp", true, []string{"opencode", "omp"}},
		{"opencode", false, []string{"omp"}},
	} {
		if err := s.SetRemoved(step.harness, step.removed); err != nil {
			t.Fatal(err)
		}
		got, err := s.Removed()
		if err != nil || !slices.Equal(got, step.want) {
			t.Fatalf("%+v: %v %v", step, got, err)
		}
	}
	cfg, _, _ := config.Paths{Dir: dir}.LoadConfig()
	if cfg.CIRedirect() || !slices.Equal(cfg.HooksRemoved(), []string{"omp"}) {
		t.Fatalf("config %+v", cfg.Hooks)
	}
	if _, err := s.Set(wire.HookSettings{CIRedirect: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Removed(); !slices.Equal(got, []string{"omp"}) {
		t.Fatalf("Set lost the record: %v", got)
	}
}
