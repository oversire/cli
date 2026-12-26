package digest

import (
	"strings"

	"github.com/oversire/cli/internal/session"
)

// Claude is the agent-wire harness name of Claude Code.
const Claude = "claude"

const (
	promptChars     = 120
	closingChars    = 700
	lastPromptChars = 1500
)

type claudeTurn struct {
	prompt      string
	text        []string
	tools       int
	interrupted bool
}

// finishDigest applies the shared turn rules to the turns of a session.
func finishDigest(harness, sessionID string, turns []*claudeTurn, b *session.HistoryBudget, source string) session.SessionDigest {
	earlier, full, maxChars := b.Values()
	kept := turns[:0]
	for _, t := range turns {
		if len(t.text) > 0 {
			kept = append(kept, t)
		}
	}
	full = min(max(full, 0), len(kept))
	head, tail := kept[:len(kept)-full], kept[len(kept)-full:]
	d := session.SessionDigest{
		Harness: harness, SessionID: sessionID, Source: source, Turns: len(kept),
		Earlier: []session.EarlierTurn{}, Last: []session.LastTurn{}, Truncated: len(head) > earlier,
	}
	if earlier > 0 {
		for _, t := range head[max(len(head)-earlier, 0):] {
			d.Earlier = append(d.Earlier, session.EarlierTurn{
				Prompt: first(t.prompt, promptChars), Closing: first(t.text[len(t.text)-1], closingChars), Interrupted: t.interrupted,
			})
		}
	}
	for _, t := range tail {
		text := []rune(strings.Join(t.text, "\n\n"))
		if len(text) > maxChars {
			text, d.Truncated = text[len(text)-maxChars:], true
		}
		d.Last = append(d.Last, session.LastTurn{
			Prompt: first(t.prompt, lastPromptChars), Text: string(text), Tools: t.tools, Interrupted: t.interrupted,
		})
	}
	return d
}

// isNotice is true for harness and Orca notices (task, artifact, command output). They start with a tag.
func isNotice(text string) bool {
	return strings.HasPrefix(text, "<") && !strings.HasPrefix(text, "<pasted")
}

// pyStrip is str.strip() of Python. Python also strips U+001C to U+001F.
func pyStrip(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return (r >= 0x1c && r <= 0x1f) || isSpace(r)
	})
}

func isSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// first keeps the first n code points of s.
func first(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
