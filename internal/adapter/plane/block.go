package plane

import (
	"context"
	"strings"

	"github.com/oversire/cli/internal/vendors"
)

// The marker lines of the block. An item that Cat Eye wrote keeps its pair until the next write.
var blockMarkers = [][2]string{ //nolint:gochecknoglobals // a fixed table that no code changes
	{"OverSire block ▾ (OverSire updates this part)", "OverSire block ▴"},
	{"Cat Eye block ▾ (Cat Eye updates this part)", "Cat Eye block ▴"},
}

// SetBlock puts the block into the raw HTML: Markdown loses parts of the text of a person.
func (t *tracker) SetBlock(ctx context.Context, i vendors.ItemRef, markdown string) (bool, error) {
	var r struct {
		ID   ref    `json:"id"`
		HTML string `json:"description_html"`
	}
	if err := t.get(ctx, t.itemPath(i), nil, &r); err != nil {
		return false, err
	}
	if r.ID == "" {
		return false, vendors.Decoding("Plane gave no work item")
	}
	body, changed, err := mergeBlock(r.HTML, markdown)
	if err != nil || !changed {
		return false, err
	}
	defer t.dropIndex(i.Project.ID)
	return true, t.patch(ctx, t.itemPath(i), map[string]string{"description_html": body})
}

// mergeBlock replaces the last block of body, or adds it at the end.
func mergeBlock(body, text string) (merged string, changed bool, err error) {
	block := "<p>" + blockMarkers[0][0] + "</p>" + html(text) + "<p>" + blockMarkers[0][1] + "</p>"
	at, pair := -1, blockMarkers[0]
	for _, m := range blockMarkers {
		if n := strings.LastIndex(body, m[0]); n > at {
			at, pair = n, m
		}
	}
	if at < 0 {
		return body + block, true, nil
	}
	open := strings.LastIndex(body[:at], "<p")
	end := strings.Index(body[at:], pair[1])
	shut := -1
	if end >= 0 {
		shut = strings.Index(body[at+end:], "</p>")
	}
	if open < 0 || shut < 0 {
		return "", false, vendors.Decoding("The OverSire block of the item has no end")
	}
	stop := at + end + shut + len("</p>")
	// The editor adds attributes to the lines. Only a change of the text is a change.
	name := func(string) string { return "" }
	if markdown(body[open:stop], name) == markdown(block, name) {
		return body, false, nil
	}
	return body[:open] + block + body[stop:], true, nil
}
