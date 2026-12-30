package notices

import (
	"regexp"
	"strings"

	"github.com/oversire/cli/internal/core/app"
)

var (
	// The parts of Markdown and HTML that a notice does not show: code blocks, images, tags and line marks.
	hidden = regexp.MustCompile("(?s)```.*?```|!\\[[^\\]]*\\]\\([^)]*\\)|<[^>]*>|(?m:^\\s*(?:#{1,6}|>|[-*+]|\\d+\\.)\\s+)")
	// What is not part of a paragraph: code blocks, also with no end, and headings.
	noText    = regexp.MustCompile("(?s:```.*?(?:```|$))|(?m:^\\s*#{1,6}\\s.*$)")
	paragraph = regexp.MustCompile(`\n\s*\n`)
	// A dot in a version or a file name does not end a sentence.
	sentenceEnd = regexp.MustCompile(`[.!?]\s\p{Lu}`)
	linked      = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	marks       = strings.NewReplacer("**", "", "__", "", "~~", "", "`", "") //nolint:gochecknoglobals // a constant table
)

// excerpt gives the plain text of a Markdown text on one line, clipped to limit bytes.
func excerpt(markdown string, limit int) string {
	text := marks.Replace(linked.ReplaceAllString(hidden.ReplaceAllString(markdown, " "), "$1"))
	return app.ClipWithEllipsis(strings.Join(strings.Fields(text), " "), limit)
}

// firstSentence gives the first sentence of the first paragraph of a Markdown text, as excerpt does.
func firstSentence(markdown string, limit int) string {
	for _, p := range paragraph.Split(noText.ReplaceAllString(markdown, "\n\n"), -1) {
		text := excerpt(p, len(p))
		if text == "" {
			continue
		}
		if at := sentenceEnd.FindStringIndex(text); at != nil {
			text = text[:at[0]+1]
		}
		return app.ClipWithEllipsis(text, limit)
	}
	return ""
}
