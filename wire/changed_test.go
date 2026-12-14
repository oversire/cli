package wire

import (
	"slices"
	"testing"
)

func TestChangedFields(t *testing.T) {
	v := func(s string) *string { return &s }
	old := AgentDef{Name: "a", CLI: "claude", Flags: []string{}, Env: nil}
	for _, c := range []struct {
		name string
		next AgentDef
		want []string
	}{
		{"same", AgentDef{Name: "a", CLI: "claude", Flags: nil, Env: []AgentEnvVar{}}, []string{}},
		{"stamp", AgentDef{Name: "a", CLI: "claude", UpdatedBy: "x"}, []string{}},
		{"fields in order", AgentDef{Name: "a", CLI: "codex", Model: "m", Env: []AgentEnvVar{{Key: "K", Value: v("1")}}}, []string{"cli", "model", "env"}},
		{"pointer value", AgentDef{Name: "a", CLI: "claude", Account: "claude:x"}, []string{"account"}},
	} {
		if got := ChangedFields(old, c.next); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
