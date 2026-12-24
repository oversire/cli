package groom

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/oversire/cli/wire"
)

const fence = "oversire-result"

// parseResult reads the last oversire-result block of a message, else the last JSON object with proposals.
func parseResult(text string) (wire.GroomResult, bool) {
	if block, ok := lastBlock(text); ok {
		return decodeResult(block)
	}
	end := strings.LastIndex(text, `"proposals"`)
	for end > 0 {
		if end = strings.LastIndexByte(text[:end], '{'); end < 0 {
			break
		}
		if r, ok := decodeResult(text[end:]); ok {
			return r, true
		}
	}
	return wire.GroomResult{}, false
}

// lastBlock gives the body of the last closed oversire-result block.
func lastBlock(text string) (last string, found bool) {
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

// decodeResult reads the object at the start of text. An agent can leave out a field: a line with no kind drops,
// and the other lines stay.
func decodeResult(text string) (wire.GroomResult, bool) {
	var raw struct {
		Proposals []json.RawMessage `json:"proposals"`
		Skipped   json.RawMessage   `json:"skipped"`
		Findings  json.RawMessage   `json:"findings"`
	}
	if json.NewDecoder(strings.NewReader(text)).Decode(&raw) != nil || raw.Proposals == nil {
		return wire.GroomResult{}, false
	}
	out := wire.GroomResult{Proposals: []wire.GroomProposal{}}
	for _, data := range raw.Proposals {
		var p wire.GroomProposal
		var wrong *json.UnmarshalTypeError // the other fields are read
		if err := json.Unmarshal(data, &p); err != nil && !errors.As(err, &wrong) || p.Kind == "" {
			continue
		}
		if p.Keys == nil {
			p.Keys = []string{}
		}
		if p.Confidence != "sure" {
			p.Confidence = "maybe"
		}
		if p.Relation != nil && (p.Relation.Kind == "" || p.Relation.Key == "") {
			p.Relation = nil
		}
		out.Proposals = append(out.Proposals, p)
	}
	_ = json.Unmarshal(raw.Skipped, &out.Skipped) // a wrong value is no value
	_ = json.Unmarshal(raw.Findings, &out.Findings)
	return out, true
}
