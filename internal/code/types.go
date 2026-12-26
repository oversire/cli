package code

import (
	"encoding/json"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

// CapChangeActions is a flag: it has no interface.
const CapChangeActions vendors.Capability = "changeActions"

// A pull request or a merge request.
//
//contract:refs
type ChangeRef struct {
	Repo   vendors.RepoRef `json:"repo"`
	Number int             `json:"number"`
	URL    string          `json:"url" contract:"format=uri"`
}

func ChangeSubject(r ChangeRef) event.SubjectRef {
	b, _ := json.Marshal(r)
	return event.SubjectRef{Kind: "change", Ref: b}
}

type ChangeActionType string

const (
	ChangeApprove        ChangeActionType = "approve"
	ChangeRequestChanges ChangeActionType = "request-changes"
	ChangeComment        ChangeActionType = "comment"
	ChangeMerge          ChangeActionType = "merge"
	ChangeClose          ChangeActionType = "close"
)

//contract:actions raw
//contract:raw {"oneOf":[{"additionalProperties":false,"properties":{"body":{"type":"string"},"type":{"const":"approve"}},"required":["type"],"type":"object"},{"additionalProperties":false,"properties":{"body":{"type":"string"},"type":{"const":"request-changes"}},"required":["type","body"],"type":"object"},{"additionalProperties":false,"properties":{"body":{"type":"string"},"type":{"const":"comment"}},"required":["type","body"],"type":"object"},{"additionalProperties":false,"properties":{"headSha":{"description":"The head commit that the merge expects. A merge of another head is refused.","pattern":"^[0-9a-f]{7,40}$","type":"string"},"method":{"$ref":"#/$defs/MergeMethod"},"type":{"const":"merge"}},"required":["type","method"],"type":"object"},{"additionalProperties":false,"properties":{"type":{"const":"close"}},"required":["type"],"type":"object"}]}
type ChangeAction struct {
	Type   ChangeActionType     `json:"type"`
	Body   string               `json:"body,omitempty"`
	Method settings.MergeMethod `json:"method,omitempty"`
	// HeadSHA is the head that a merge expects. A merge of another head is refused.
	HeadSHA string `json:"headSha,omitempty"`
}

// MarshalJSON writes body also when it is empty for comment and request-changes: the schema needs it.
func (a ChangeAction) MarshalJSON() ([]byte, error) {
	type plain ChangeAction
	if a.Type != ChangeComment && a.Type != ChangeRequestChanges {
		return json.Marshal(plain(a))
	}
	return json.Marshal(struct {
		plain
		Body string `json:"body"`
	}{plain(a), a.Body})
}

// A added, M modified, D deleted, R renamed.
//
//contract:review
type FileStatus string

const (
	FileAdded    FileStatus = "A"
	FileModified FileStatus = "M"
	FileDeleted  FileStatus = "D"
	FileRenamed  FileStatus = "R"
)
