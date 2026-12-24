package ai_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/wire"
)

// testdata/prompts.json holds the inputs of PromptGoldenTests of the app and their text in Golden/prompts.json.
func TestRender(t *testing.T) {
	type golden struct {
		Kind         string
		Input        wire.AIInput
		System, User string
		MaxTokens    int
	}
	b, err := os.ReadFile("testdata/prompts.json")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]golden{}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ai.Render(tc.Kind, tc.Input)
			if err != nil || got != (ai.Prompt{System: tc.System, User: tc.User, MaxTokens: tc.MaxTokens}) {
				t.Fatalf("%v\n%q\n%q\n%d", err, got.System, got.User, got.MaxTokens)
			}
		})
	}
	// One pass: a value that holds a tag stays as it is.
	in := wire.AIInput{Text: "{{x}}", Context: map[string]string{"x": " y "}}
	if got := ai.Fill("ping", "{{text}} {{x|trim}}{{#if none}} no{{/if}}", in); got != "{{x}} y" {
		t.Fatalf("%q", got)
	}
	if _, err := ai.Render("nothing", wire.AIInput{}); err == nil || err.Error() != "No prompt for the AI task nothing." {
		t.Fatal(err)
	}
}
