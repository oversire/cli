// Package keepgoing answers the "go on" questions at the end of a turn after a set time.
package keepgoing

import (
	"regexp"
	"strings"

	"github.com/oversire/cli/wire"
)

var (
	sentenceEnd = regexp.MustCompile(`[.!?]\s+`)
	listLine    = regexp.MustCompile(`^\s*(\d+[.)]|[-*•]|[a-z][.)])\s`)
	goOnPhrase  = regexp.MustCompile(`\b(shall i|should i|do you want me to|want me to|can i go on|ready to)\b|(^|\s)proceed\?$`)
	whStart     = regexp.MustCompile(`^(what|which|where|how|why|who|when)\b`)
)

// GoOn tells if the question is a plain go on question. question is the last paragraph of the message.
// When it is not, reason tells why.
func GoOn(question, message string) (bool, wire.KeepGoingReason) {
	sentence := lastSentence(question)
	switch {
	case !strings.HasSuffix(sentence, "?"):
		return false, wire.KeepReasonNotGoOn
	case strings.Contains(" "+sentence+" ", " or "):
		return false, wire.KeepReasonChoice
	case hasList(message):
		return false, wire.KeepReasonOptions
	case whStart.MatchString(sentence), !goOnPhrase.MatchString(sentence):
		return false, wire.KeepReasonNotGoOn
	}
	return true, ""
}

// lastSentence gives the last sentence of the text in lower case, with no markup at its ends.
func lastSentence(text string) string {
	text = strings.ToLower(strings.TrimRight(strings.TrimSpace(text), "*_\"'”’) \t\r\n"))
	if ends := sentenceEnd.FindAllStringIndex(text, -1); len(ends) > 0 {
		text = text[ends[len(ends)-1][1]:]
	}
	return strings.Trim(strings.Join(strings.Fields(text), " "), "*_\"'“‘( ")
}

// hasList tells if the last two paragraphs of the message, with no code blocks, have two list lines or more.
func hasList(message string) bool {
	var prose []string
	code := false
	for _, line := range strings.Split(message, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			code = !code
			prose = append(prose, "")
		} else if code {
			prose = append(prose, "")
		} else {
			prose = append(prose, line)
		}
	}
	var paras []string
	for _, p := range strings.Split(strings.Join(prose, "\n"), "\n\n") {
		if strings.TrimSpace(p) != "" {
			paras = append(paras, p)
		}
	}
	if len(paras) > 2 {
		paras = paras[len(paras)-2:]
	}
	n := 0
	for _, p := range paras {
		for _, line := range strings.Split(p, "\n") {
			if listLine.MatchString(strings.ToLower(line)) {
				n++
			}
		}
	}
	return n >= 2
}
