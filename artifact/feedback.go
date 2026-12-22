package artifact

import (
	"fmt"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/wire"
)

// The caps of the message of a batch.
const (
	maxFeedbackText     = 400
	maxFeedbackComments = 20
	maxFeedbackMessage  = 8000
)

// feedbackMessage makes the short text that the daemon gives to the agent for the batch b of the record: the batch,
// the note, each comment with the line of its place, and the commands to read more and to answer. A comment text
// and a place line are maxFeedbackText characters at most. A message holds maxFeedbackComments comments and
// maxFeedbackMessage bytes. The rest stays in the store, and the agent reads it with comment ls.
func feedbackMessage(rec Record, b artifacts.Batch, list []artifacts.Comment) string {
	var m strings.Builder
	word := "comments"
	if len(list) == 1 {
		word = "comment"
	}
	fmt.Fprintf(&m, "Feedback %s on artifact %s, v%d (%d %s, from %s).\n", b.ID, rec.ID, b.Version, len(list), word, b.Author)
	if b.Note != "" {
		fmt.Fprintf(&m, "Note: %s\n", wire.ClipWithEllipsis(b.Note, maxFeedbackText))
	}
	tail := fmt.Sprintf("Crops: oversire artifact feedback show %s --crops\nAnswer: oversire artifact comment reply <c> \"<text>\" [--addressed v%d]",
		b.ID, latestVersion(rec)+1)
	for i, com := range list {
		block := fmt.Sprintf("%s %s\n%s\n", com.ID, wire.ClipWithEllipsis(anchorLine(com.Anchor), maxFeedbackText), wire.ClipWithEllipsis(com.Text, maxFeedbackText))
		more := fmt.Sprintf("… and %d more: oversire artifact feedback show %s\n", len(list)-i, b.ID)
		if i == maxFeedbackComments || m.Len()+len(block)+len(more)+len(tail) > maxFeedbackMessage {
			m.WriteString(more)
			break
		}
		m.WriteString(block)
	}
	return m.String() + tail
}

// anchorLine names the place of a comment for an agent: the kind, the board, the block, the tag of the element, the
// text or the quote, and the data-oid.
func anchorLine(a artifacts.Anchor) string {
	var b strings.Builder
	kind := a.Kind()
	b.WriteString(string(kind))
	if a.Board != "" && kind != artifacts.AnchorBoard {
		b.WriteString(" board " + a.Board)
	}
	if a.Element != nil && a.Element.Tag != "" {
		b.WriteString(" " + a.Element.Tag)
	}
	switch kind {
	case artifacts.AnchorText:
		if a.Block != "" {
			b.WriteString(" in " + a.Block)
		}
		fmt.Fprintf(&b, " %q", a.Quote)
	case artifacts.AnchorElement:
		if a.Element.Text != "" {
			fmt.Fprintf(&b, " %q", a.Element.Text)
		}
		if a.Element.OID != "" {
			b.WriteString(" [data-oid=" + a.Element.OID + "]")
		}
	case artifacts.AnchorBlock:
		b.WriteString(" " + a.Block)
	case artifacts.AnchorBoard:
		b.WriteString(" " + a.Board)
	}
	return b.String()
}
