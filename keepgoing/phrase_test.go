package keepgoing

import (
	"testing"

	"github.com/oversire/cli/wire"
)

func TestGoOn(t *testing.T) {
	list := "Two ways:\n\n1. Use SQLite.\n2. Use JSON files.\n\nWhich one shall I do?"
	cases := []struct {
		name, question, message string
		ok                      bool
		reason                  wire.KeepGoingReason
	}{
		{"shall", "Shall I run the full tests now?", "", true, ""},
		{"want you", "Do you want me to go on with part 4?", "", true, ""},
		{"want me", "Want me to push?", "", true, ""},
		{"proceed", "Proceed?", "", true, ""},
		{"ready", "Ready to merge?", "", true, ""},
		{"markup", "**Should I go on?**", "", true, ""},
		{"after a sentence", "Done. Should I go on?", "", true, ""},
		{"choice", "Do you want SQLite or JSON files for the store?", "", false, wire.KeepReasonChoice},
		{"what", "What port should I use?", "", false, wire.KeepReasonNotGoOn},
		{"options", "Which one shall I do?", list, false, wire.KeepReasonOptions},
		{"no mark", "Is this right.", "", false, wire.KeepReasonNotGoOn},
		{"no phrase", "Is this right?", "", false, wire.KeepReasonNotGoOn},
		{"code before", "Should I go on?", "Here is the diff:\n\n```\n- a\n- b\n- c\n```\n\nShould I go on?", true, ""},
		{"one list line", "Should I go on?", "Changed:\n\n- one file\n\nShould I go on?", true, ""},
		{"word inside", "Is the shallow copy fine?", "", false, wire.KeepReasonNotGoOn},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			message := c.message
			if message == "" {
				message = c.question
			}
			ok, reason := GoOn(c.question, message)
			if ok != c.ok || reason != c.reason {
				t.Fatalf("GoOn(%q) = %v %q, want %v %q", c.question, ok, reason, c.ok, c.reason)
			}
		})
	}
}
