package groom

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/oversire/cli/enhance"
	"github.com/oversire/cli/wire"
)

// parseResult reads the last oversire-result block of a message, else the last JSON object with proposals.
func parseResult(text string) (wire.GroomResult, bool) {
	if block, ok := enhance.ResultBlock(text); ok {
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
