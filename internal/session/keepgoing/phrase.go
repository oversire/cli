// Package keepgoing answers the "go on" questions at the end of a turn after a set time.
package keepgoing

import (
	"regexp"
	"strings"

	"github.com/oversire/cli/internal/session"
)

var (
	sentenceEnd = regexp.MustCompile(`[.!?]\s+`)
	listLine    = regexp.MustCompile(`^\s*(\d+[.)]|[-*•]|[a-z][.)])\s`)
	goOnPhrase  = regexp.MustCompile(`\b(shall i|should i|do you want me to|want me to|can i go on|ready to)\b|(^|\s)proceed\?$`)
	whStart     = regexp.MustCompile(`^(what|which|where|how|why|who|when)\b`)

	whWord     = regexp.MustCompile(`^(what|which|where|how|why|who|whom|whose|when)('s)?$`)
	quoteLine  = regexp.MustCompile(`(?m)^[ \t]*>.*$`)
	inlineCode = regexp.MustCompile("`[^`\\n]*`")
	quoted     = regexp.MustCompile(`"[^"\n]*"|“[^”\n]*”`)
	courtesy   = regexp.MustCompile(`^((thanks|thank you|thx|ty|please|pls|cheers)[\s,.!?]*)+$`)
)

//nolint:gochecknoglobals // fixed word lists that no code changes
var (
	auxWords = wordSet("is are am was were do does did can could would will should shall may might has have had " +
		"isn't aren't wasn't weren't don't doesn't didn't can't couldn't wouldn't won't shouldn't shan't hasn't haven't hadn't")
	askFirst     = wordSet("is are was were does did has isn't aren't wasn't weren't doesn't didn't hasn't")
	askModal     = wordSet("do can could would will should shall")
	askSubject   = wordSet("i we you they there")
	requestModal = wordSet("can could would will")
	requestStart = wordSet("please pls kindly")
	requestSkip  = wordSet("please pls kindly just also")
	explainVerbs = wordSet("explain tell describe clarify")
)

func wordSet(list string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(list) {
		m[w] = true
	}
	return m
}

// GoOn tells if the question is a plain go on question. question is the last paragraph of the message.
// When it is not, reason tells why.
func GoOn(question, message string) (bool, session.KeepGoingReason) {
	sentence := lastSentence(question)
	switch {
	case !strings.HasSuffix(sentence, "?"):
		return false, session.KeepReasonNotGoOn
	case strings.Contains(" "+sentence+" ", " or "):
		return false, session.KeepReasonChoice
	case hasList(message):
		return false, session.KeepReasonOptions
	case whStart.MatchString(sentence), !goOnPhrase.MatchString(sentence):
		return false, session.KeepReasonNotGoOn
	}
	return true, ""
}

// Inquiry tells if the last sentence of the prompt, in the words of the user, is a question and not a request.
func Inquiry(prompt string) bool {
	text := quoteLine.ReplaceAllString(prose(prompt), "")
	text = quoted.ReplaceAllString(inlineCode.ReplaceAllString(text, " "), " ")
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		return false
	}
	words, mark := lastWords(text)
	return len(words) > 0 && asks(words, mark)
}

// lastWords gives the words of the last sentence that is not only courtesy. mark tells if it ends with "?".
func lastWords(text string) (words []string, mark bool) {
	all := sentences(strings.ReplaceAll(text, "’", "'"))
	for len(all) > 0 && courtesy.MatchString(all[len(all)-1]) {
		all = all[:len(all)-1]
	}
	if len(all) == 0 {
		return nil, false
	}
	sentence := all[len(all)-1]
	mark = strings.HasSuffix(strings.TrimRight(sentence, "!"), "?")
	for _, w := range strings.Fields(sentence) {
		if w = strings.Trim(w, `.,;:!?"'()[]*_…`); w != "" {
			words = append(words, w)
		}
	}
	return words, mark
}

// asks tells if the words of a sentence are a question and not a request.
func asks(words []string, mark bool) bool {
	first, second := words[0], ""
	if len(words) > 1 {
		second = words[1]
	}
	if whWord.MatchString(first) && (mark || auxWords[second] || strings.HasSuffix(first, "'s")) {
		return true
	}
	if rest, ok := requestRest(words); ok {
		return explains(rest)
	}
	switch {
	case mark, askFirst[first], askModal[first] && askSubject[second]:
		return true
	case first == "explain", first == "tell" && second == "me", first == "i" && second == "wonder", first == "i'm" && second == "wondering":
		return true
	}
	return false
}

// explains tells if the words after a request form ask for an explanation.
func explains(rest []string) bool {
	for len(rest) > 0 && requestSkip[rest[0]] {
		rest = rest[1:]
	}
	return len(rest) > 0 && explainVerbs[rest[0]]
}

// requestRest gives the words after a request form: "can you" at any place, or "please" at the start.
func requestRest(words []string) ([]string, bool) {
	for i := 0; i+1 < len(words); i++ {
		if requestModal[words[i]] && (words[i+1] == "you" || words[i+1] == "u") {
			return words[i+2:], true
		}
	}
	if requestStart[words[0]] {
		return words[1:], true
	}
	return nil, false
}

// lastSentence gives the last sentence of the text in lower case, with no markup at its ends.
func lastSentence(text string) string {
	if all := sentences(text); len(all) > 0 {
		return all[len(all)-1]
	}
	return ""
}

// sentences splits the text after a stop mark and a space. Each sentence is in lower case, with no markup at its ends.
func sentences(text string) []string {
	text = strings.ToLower(text)
	var out []string
	add := func(piece string) {
		piece = strings.Join(strings.Fields(piece), " ")
		piece = strings.Trim(strings.TrimRight(piece, "*_\"'”’) "), "*_\"'“‘( ")
		if piece != "" {
			out = append(out, piece)
		}
	}
	last := 0
	for _, m := range sentenceEnd.FindAllStringIndex(strings.TrimRight(text, "*_\"'”’) \t\r\n"), -1) {
		add(text[last:m[1]])
		last = m[1]
	}
	add(text[last:])
	return out
}

// prose gives the text with each fenced code block (``` or ~~~) replaced by empty lines. An open fence runs to the end.
func prose(text string) string {
	var out []string
	fence := ""
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		marker := ""
		switch {
		case strings.HasPrefix(t, "```"):
			marker = "```"
		case strings.HasPrefix(t, "~~~"):
			marker = "~~~"
		}
		switch {
		case fence == "" && marker != "":
			fence = marker
			out = append(out, "")
		case fence != "":
			if marker == fence {
				fence = ""
			}
			out = append(out, "")
		default:
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// hasList tells if the last two paragraphs of the message, with no code blocks, have two list lines or more.
func hasList(message string) bool {
	var paras []string
	for _, p := range strings.Split(prose(message), "\n\n") {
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
