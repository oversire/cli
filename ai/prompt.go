// Package ai runs the AI tasks of the daemon: with the agent CLI of the user or with an API key (OVERSIRE-1186).
package ai

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/oversire/cli/contract"
	"github.com/oversire/cli/wire"
)

// Prompt is the text of one call. MaxTokens 0 uses the limit of the settings.
type Prompt struct {
	System, User string
	MaxTokens    int
}

// Render fills the prompt of a task kind with the input. contract/prompts/README.md has the format.
func Render(kind string, in wire.AIInput) (Prompt, error) {
	f, ok := promptFile(kind)
	if !ok {
		return Prompt{}, fmt.Errorf("No prompt for the AI task %s.", kind) //nolint:staticcheck // a person reads the text
	}
	return Prompt{System: fill(f.system, in), User: Fill(kind, "", in), MaxTokens: f.maxTokens}, nil
}

// Fill fills the user template of a setting. An empty template uses the file of the kind.
func Fill(kind, template string, in wire.AIInput) string {
	if template == "" {
		f, _ := promptFile(kind)
		template = f.user
	}
	return fill(template, in)
}

type template struct {
	system, user string
	maxTokens    int
}

func promptFile(kind string) (template, bool) {
	raw, err := contract.Prompts.ReadFile("prompts/" + kind + ".md")
	if err != nil {
		return template{}, false
	}
	front, body, ok := strings.Cut(string(raw), "\n---\n")
	if !ok || !strings.HasPrefix(front, "---\n") {
		return template{}, false
	}
	var t template
	for line := range strings.SplitSeq(front, "\n") {
		if key, value, _ := strings.Cut(line, ":"); key == "maxTokens" {
			t.maxTokens, _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	sections := map[string][]string{}
	current := ""
	for line := range strings.SplitSeq(body, "\n") {
		switch {
		case line == "<!-- system -->" || line == "<!-- user -->":
			current = line
		case current != "":
			sections[current] = append(sections[current], line)
		}
	}
	section := func(name string) string { return strings.TrimRight(strings.Join(sections[name], "\n"), "\n") }
	t.system, t.user = section("<!-- system -->"), section("<!-- user -->")
	return t, sections["<!-- user -->"] != nil
}

// fill replaces {{name}}, {{name|trim}} and {{#if name}}…{{/if}} in one pass, so a value that holds "{{" stays as it is.
func fill(t string, in wire.AIInput) string {
	value := func(name string) string {
		if name == "text" {
			return in.Text
		}
		return in.Context[name]
	}
	var out strings.Builder
	for {
		before, rest, open := strings.Cut(t, "{{")
		tag, rest, closed := strings.Cut(rest, "}}")
		if !open || !closed {
			out.WriteString(t)
			return out.String()
		}
		out.WriteString(before)
		t = rest
		if name, ok := strings.CutPrefix(tag, "#if "); ok {
			block, after, _ := strings.Cut(t, "{{/if}}")
			if strings.TrimSpace(value(strings.TrimSpace(name))) != "" {
				out.WriteString(fill(block, in))
			}
			t = after
			continue
		}
		name, filter, _ := strings.Cut(tag, "|")
		if v := value(name); filter == "trim" {
			out.WriteString(strings.TrimSpace(v))
		} else {
			out.WriteString(v)
		}
	}
}

// Unfenced gives the whole reply without a code fence around it.
func Unfenced(reply string) string {
	t := strings.TrimSpace(reply)
	if len(t) <= 6 || !strings.HasPrefix(t, "```") || !strings.HasSuffix(t, "```") {
		return t
	}
	t = t[3 : len(t)-3]
	if first, rest, ok := strings.Cut(t, "\n"); ok && !strings.Contains(first, " ") {
		t = rest
	}
	return strings.TrimSpace(t)
}

// Object gives the text from the first { to the last } of the reply, when it is a JSON object.
func Object(reply string) (json.RawMessage, bool) {
	t := Unfenced(reply)
	a, b := strings.IndexByte(t, '{'), strings.LastIndexByte(t, '}')
	if a < 0 || b < a || !json.Valid([]byte(t[a:b+1])) {
		return nil, false
	}
	return json.RawMessage(t[a : b+1]), true
}
