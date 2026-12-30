package checks_test

import (
	"testing"

	"github.com/oversire/cli/internal/checks"
)

func TestErrorLine(t *testing.T) {
	const exit = "Process completed with exit code 1."
	for name, tt := range map[string]struct {
		messages, log []string
		want          string
	}{
		"a message with a path":  {messages: []string{exit, "holder/wire.go:197\n  cyclomatic complexity 16"}, want: "holder/wire.go:197 cyclomatic complexity 16"},
		"only the exit code":     {messages: []string{exit}, log: []string{"ok", "##[error]" + exit}},
		"a log line":             {messages: []string{exit}, log: []string{"ok", "##[error]lint: no such file", "error: later"}, want: "lint: no such file"},
		"nothing":                {},
		"a log line of no error": {log: []string{"ok"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := checks.ErrorLine([]checks.CIFailureView{{Messages: tt.messages, LogTail: tt.log}}); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}
