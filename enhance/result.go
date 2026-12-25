package enhance

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/oversire/cli/wire"
)

const (
	fence = "oversire-result"
	// originalHeading starts the section that keeps the text of the item. It is in the prompt of Enhance.
	originalHeading = "## Original note"
)

var verdicts = []string{"clear", "vague", "duplicate", "off_vision", "reproduced", "not_reproduced"}

// ResultBlock gives the body of the last closed oversire-result block of a message.
func ResultBlock(text string) (last string, found bool) {
	var ticks string
	var body []string
	ours := false
	for _, l := range strings.Split(text, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case ticks != "" && strings.HasPrefix(t, ticks) && strings.Trim(t, "`") == "":
			if ours {
				last, found = strings.Join(body, "\n"), true
			}
			ticks = ""
		case ticks != "":
			body = append(body, l)
		case strings.HasPrefix(t, "```"):
			rest := strings.TrimLeft(t, "`")
			ticks, body, ours = t[:len(t)-len(rest)], nil, strings.TrimSpace(rest) == fence
		}
	}
	return last, found
}

// parseResult reads the result block of a message, else the last JSON object with a known verdict.
func parseResult(text string) (wire.EnhanceResult, bool) {
	if block, ok := ResultBlock(text); ok {
		if r, ok := decodeResult(block); ok {
			return r, true
		}
	}
	for end := strings.LastIndexByte(text, '{'); end >= 0; end = strings.LastIndexByte(text[:end], '{') {
		if r, ok := decodeResult(text[end:]); ok {
			return r, true
		}
	}
	return wire.EnhanceResult{}, false
}

// decodeResult reads the object at the start of text. A field with a wrong form is left out.
func decodeResult(text string) (wire.EnhanceResult, bool) {
	var raw struct {
		Verdict, Description, Priority, Labels, Relations, Findings json.RawMessage
	}
	out := wire.EnhanceResult{Labels: []string{}, Relations: []wire.EnhanceRelation{}, Findings: []string{}}
	if json.NewDecoder(strings.NewReader(text)).Decode(&raw) != nil || json.Unmarshal(raw.Verdict, &out.Verdict) != nil ||
		!slices.Contains(verdicts, out.Verdict) {
		return out, false
	}
	_ = json.Unmarshal(raw.Description, &out.Description) // a wrong value is no value
	_ = json.Unmarshal(raw.Priority, &out.Priority)
	if out.Priority == "none" {
		out.Priority = ""
	}
	var labels, findings []string
	var relations []wire.EnhanceRelation
	if json.Unmarshal(raw.Labels, &labels) == nil && labels != nil {
		out.Labels = labels
	}
	if json.Unmarshal(raw.Findings, &findings) == nil && findings != nil {
		out.Findings = findings
	}
	_ = json.Unmarshal(raw.Relations, &relations)
	for _, r := range relations {
		if r.Kind != "" && r.Key != "" {
			out.Relations = append(out.Relations, r)
		}
	}
	return out, true
}

// keeping gives the new description with the original text in its last section.
func keeping(description, original string) string {
	note, body := strings.TrimSpace(original), strings.TrimSpace(description)
	if strings.Contains(strings.ToLower(body), strings.ToLower(originalHeading)) {
		return body
	}
	kept := originalHeading + "\n\n" + cmp.Or(note, "(no description)")
	if body == "" {
		return kept
	}
	return body + "\n\n" + kept
}
