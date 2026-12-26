package notices

import (
	"regexp"
	"strings"

	"github.com/oversire/cli/internal/core/app"
)

var (
	// The parts of Markdown and HTML that a notice does not show: code blocks, images, tags and line marks.
	hidden = regexp.MustCompile("(?s)```.*?```|!\\[[^\\]]*\\]\\([^)]*\\)|<[^>]*>|(?m:^\\s*(?:#{1,6}|>|[-*+]|\\d+\\.)\\s+)")
	linked = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	marks  = strings.NewReplacer("**", "", "__", "", "~~", "", "`", "") //nolint:gochecknoglobals // a constant table
)

// excerpt gives the plain text of a Markdown text on one line, clipped to limit bytes.
func excerpt(markdown string, limit int) string {
	text := marks.Replace(linked.ReplaceAllString(hidden.ReplaceAllString(markdown, " "), "$1"))
	return app.ClipWithEllipsis(strings.Join(strings.Fields(text), " "), limit)
}
