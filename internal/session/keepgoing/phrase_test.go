package keepgoing

import (
	"testing"

	"github.com/oversire/cli/internal/session"
)

func TestGoOn(t *testing.T) {
	list := "Two ways:\n\n1. Use SQLite.\n2. Use JSON files.\n\nWhich one shall I do?"
	cases := []struct {
		name, question, message string
		ok                      bool
		reason                  session.KeepGoingReason
	}{
		{"shall", "Shall I run the full tests now?", "", true, ""},
		{"want you", "Do you want me to go on with part 4?", "", true, ""},
		{"want me", "Want me to push?", "", true, ""},
		{"proceed", "Proceed?", "", true, ""},
		{"ready", "Ready to merge?", "", true, ""},
		{"markup", "**Should I go on?**", "", true, ""},
		{"after a sentence", "Done. Should I go on?", "", true, ""},
		{"choice", "Do you want SQLite or JSON files for the store?", "", false, session.KeepReasonChoice},
		{"what", "What port should I use?", "", false, session.KeepReasonNotGoOn},
		{"options", "Which one shall I do?", list, false, session.KeepReasonOptions},
		{"no mark", "Is this right.", "", false, session.KeepReasonNotGoOn},
		{"no phrase", "Is this right?", "", false, session.KeepReasonNotGoOn},
		{"code before", "Should I go on?", "Here is the diff:\n\n```\n- a\n- b\n- c\n```\n\nShould I go on?", true, ""},
		{"one list line", "Should I go on?", "Changed:\n\n- one file\n\nShould I go on?", true, ""},
		{"tilde code before", "Should I go on?", "Here is the diff:\n\n~~~\n- a\n- b\n- c\n~~~\n\nShould I go on?", true, ""},
		{"word inside", "Is the shallow copy fine?", "", false, session.KeepReasonNotGoOn},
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

func TestInquiry(t *testing.T) {
	cases := []struct {
		name, prompt string
		want         bool
	}{
		{"evidence could it", "for dce eval run, could it just use my authed account on my machine?", true},
		{"evidence does it", "let's look at e2e evals.\n\n... does it only work with anthropic key?", true},
		{"wh no mark", "Why does the build fail", true},
		{"how would you", "How would you fix this?", true},
		{"aux no mark", "Does it work offline", true},
		{"do we", "Do we need a migration", true},
		{"choice question", "Should we use SQLite or JSON?", true},
		{"courtesy after", "Is the cache warm? Thanks!", true},
		{"task then question", "Add OpenAI support. Does it also need a new env var?", true},
		{"can you explain", "Can you explain why the hub drops events?", true},
		{"tell me", "Tell me what changed in the hub", true},
		{"question then log", "Why does this fail?\n\n```\nerror: boom\n```", true},
		{"imperative", "Fix the failing test in hooks.", false},
		{"can you fix", "Can you fix the failing test?", false},
		{"request inside", "For the tests, can you add a retry?", false},
		{"please", "Please run the full tests.", false},
		{"question then task", "Does it only work with an Anthropic key? If so, add OpenAI support.", false},
		{"when clause", "When you are done, run the tests.", false},
		{"do it", "Do it.", false},
		{"quoted mark", `Rename the flag to "ready?"`, false},
		{"quote line", "> Shall I go on?\n\nYes, go on.", false},
		{"code with mark", "This fails:\n\n```\nwhat is nil?\n```\n\nFix it.", false},
		{"own reply", "Yes, continue.", false},
		{"yes", "yes", false},
		{"slash command", "/oversire work OVERSIRE-12", false},
		{"empty", "", false},
		{"what about", "what about the cache", false},
		{"open fence", "Why does it fail?\n\n```\nlog without end\nFix it.", true},
		{"tilde fence", "This fails:\n\n~~~\nwhat is nil?\n~~~\n\nFix it.", false},
		{"inline code", "Rename `ready?` to done.", false},
		{"curly quote", "Rename the flag to “ready?”", false},
		{"please explain", "Please just explain how the hub works.", true},
		{"only courtesy", "Thanks!", false},
		{"contraction", "What's the port?", true},
		{"can't task", "Don't add a retry.", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Inquiry(c.prompt); got != c.want {
				t.Fatalf("Inquiry(%q) = %v, want %v", c.prompt, got, c.want)
			}
		})
	}
}
