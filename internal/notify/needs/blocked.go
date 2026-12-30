package needs

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/tracker/source"
)

// The signs that a message asks the user for steps. A weak sign counts only while the item is open.
var (
	strongSigns = []string{ //nolint:gochecknoglobals // a constant table
		"need you", "needs you", "i can't do", "i cannot do", "manual check", "your approval", "tell me when",
		"when you have done", "you need to", "you must", "waiting for your", "your go-ahead"}
	weakSigns = []string{"not set", "still blocked", "not ready yet"} //nolint:gochecknoglobals // a constant table
	tellSign  = regexp.MustCompile(`(?i)\bwhen [^.?!]{1,100}, tell me\b`)
	bullet    = regexp.MustCompile(`^([-*•]|\d+[.)])\s+`)
	// stepKinds gives the kind of a step from its words. The first hit wins.
	stepKinds = []struct { //nolint:gochecknoglobals // a constant table
		kind  string
		words []string
	}{
		{"secret", []string{"secret", "token", "api key", "password", "credential", "not set"}},
		{"approval", []string{"approv", "go-ahead", "go ahead"}},
		{"login", []string{"login", "log in", "sign in", "passkey", "oauth"}},
		{"deploy", []string{"deploy", "release", "publish", "upload"}},
		{"manual-check", []string{"check", "test", "verify", "capture", "permission", "connect", "button", "opens"}},
	}
	kindNames = map[string]string{"manual-check": "manual check", "secret": "secret", "approval": "approval", "login": "login", "deploy": "deploy"} //nolint:gochecknoglobals // a constant table
)

func has(s string, signs []string) bool {
	s = strings.ReplaceAll(strings.ToLower(s), "’", "'")
	return slices.ContainsFunc(signs, func(w string) bool { return strings.Contains(s, w) })
}

func strong(s string) bool { return has(s, strongSigns) || tellSign.MatchString(s) }

// blockedSteps reads the last message of an agent with no AI. false: no clear sign.
func blockedSteps(message string, status source.StatusCategory) ([]aijobs.Step, bool) {
	var hard, soft []string
	for _, block := range strings.Split(message, "\n\n") {
		if strong(block) {
			hard = append(hard, block)
		}
		if has(block, weakSigns) {
			soft = append(soft, block)
		}
	}
	isOpen := status == "" || status == source.StatusTodo || status == source.StatusProgress || status == source.StatusBlocked
	if len(hard) == 0 && (len(soft) == 0 || !isOpen) {
		return nil, false
	}
	fallback := stepKind(strings.Join(slices.Concat(hard, soft), "\n"), "other")
	texts := stepTexts(hard, soft)
	out := []aijobs.Step{}
	for _, t := range texts[:min(len(texts), 8)] {
		if r := []rune(t); len(r) > 200 {
			t = string(r[:200])
		}
		out = append(out, aijobs.Step{Text: t, Kind: stepKind(t, fallback)})
	}
	return out, true
}

// stepTexts gives the list items of the blocks with a sign, else their sentences with a sign.
func stepTexts(hard, soft []string) []string {
	texts := bullets(hard)
	if len(texts) == 0 {
		texts = bullets(soft)
	}
	if len(texts) > 0 {
		return texts
	}
	for _, block := range slices.Concat(hard, soft) {
		for _, s := range strings.Split(strings.ReplaceAll(block, "\n", " "), ". ") {
			if s = plain(s); strong(s) || has(s, weakSigns) {
				texts = append(texts, s)
			}
		}
	}
	return texts
}

func bullets(blocks []string) (out []string) {
	for _, block := range blocks {
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSpace(line)
			if mark := bullet.FindString(line); mark != "" {
				out = append(out, plain(line[len(mark):]))
			}
		}
	}
	return out
}

func plain(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "**", ""), "`", ""))
}

func stepKind(s, fallback string) string {
	for _, k := range stepKinds {
		if has(s, k.words) {
			return k.kind
		}
	}
	return fallback
}

// stepWords gives the steps: the text of one step, or "2 manual checks: <step>, <step>" or "3 steps for you: <step>, …".
func stepWords(steps []aijobs.Step) string {
	switch len(steps) {
	case 0:
		return "Blocked on you"
	case 1:
		return steps[0].Text
	}
	var texts []string
	for _, s := range steps {
		texts = append(texts, s.Text)
	}
	what := cmp.Or(kindNames[steps[0].Kind], "step") + "s"
	if slices.ContainsFunc(steps, func(s aijobs.Step) bool { return s.Kind != steps[0].Kind }) {
		what = "steps for you"
	}
	return fmt.Sprintf("%d %s: %s", len(steps), what, strings.Join(texts, ", "))
}
