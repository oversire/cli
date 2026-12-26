package app_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
)

func TestChangedFields(t *testing.T) {
	t.Parallel()
	type row struct {
		Key string `json:"key"`
	}
	type def struct {
		Name      string   `json:"name"`
		CLI       string   `json:"cli,omitempty"`
		Account   string   `json:"account,omitempty"`
		Model     string   `json:"model,omitempty"`
		Flags     []string `json:"flags,omitempty"`
		Env       []row    `json:"env"`
		UpdatedBy string   `json:"updatedBy,omitempty"`
	}
	old := def{Name: "a", CLI: "claude", Flags: []string{}, Env: nil}
	for _, c := range []struct {
		name string
		next def
		want []string
	}{
		{"same", def{Name: "a", CLI: "claude", Flags: nil, Env: []row{}}, []string{}},
		{"stamp", def{Name: "a", CLI: "claude", UpdatedBy: "x"}, []string{}},
		{"fields in order", def{Name: "a", CLI: "codex", Model: "m", Env: []row{{Key: "K"}}}, []string{"cli", "model", "env"}},
		{"one field", def{Name: "a", CLI: "claude", Account: "claude:x"}, []string{"account"}},
	} {
		if got := app.ChangedFields(old, c.next); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRandomHex(t *testing.T) {
	t.Parallel()
	a, b := app.RandomHex(4), app.RandomHex(4)
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(a) || a == b {
		t.Fatal(a, b)
	}
}

func TestClip(t *testing.T) {
	t.Parallel()
	if app.Clip("ok", 5) != "ok" {
		t.Fatal("short text changed")
	}
	if c := app.Clip(strings.Repeat("é", 6), 5); len([]rune(c)) != 5 || strings.Contains(c, "…") {
		t.Fatal(c)
	}
	if s := strings.Repeat("é", 5); app.Clip(s, 5) != s {
		t.Fatal("text of n runes changed")
	}
}

func TestClipWithEllipsis(t *testing.T) {
	t.Parallel()
	c := app.ClipWithEllipsis(strings.Repeat("é", 600), 500)
	if len([]rune(c)) != 500 || !strings.HasSuffix(c, "…") {
		t.Fatal(len([]rune(c)))
	}
	if app.ClipWithEllipsis("ok", 500) != "ok" {
		t.Fatal("short text changed")
	}
	if s := strings.Repeat("é", 500); app.ClipWithEllipsis(s, 500) != s {
		t.Fatal("text of n runes changed")
	}
}
