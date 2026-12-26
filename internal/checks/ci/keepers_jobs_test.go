package ci_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/checks/ci"
)

func TestCleanLog(t *testing.T) {
	long := strings.Repeat("é", 230)
	for _, c := range []struct {
		name, raw string
		lines     int
		want      []string
	}{
		{"time stamp", "2026-10-01T23:14:09.48Z FAIL\tpkg\t300s", 9, []string{"FAIL\tpkg\t300s"}},
		{"color codes, also with a lost escape", "2026-10-01T23:14:09Z \x1b[32mok\x1b[0m pkg\n[90m12:00[0m INF done", 9, []string{"ok pkg", "12:00 INF done"}},
		{"empty and group lines", "##[group]Run x\n\n   \r\n##[endgroup]\nkept\r\n", 9, []string{"kept"}},
		{"long line", long, 9, []string{strings.Repeat("é", 220) + "…"}},
		{"last lines", "a\nb\nc\n", 2, []string{"b", "c"}},
		{"nothing", "", 9, []string{}},
	} {
		if got := ci.CleanLog(c.raw, c.lines); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}
