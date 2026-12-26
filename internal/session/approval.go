package session

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/core/event"
)

// Auto-approve and Keep going. Contract: contract/schema/approvals.json.

// An agent asks for a permission. No answer before expiresAt is a deny.
//
//contract:work-order
type PermissionPrompt struct {
	ID string `json:"id" contract:"minLength=1"`
	// The tool or the kind of the request, for example Bash or edit.
	Tool string `json:"tool"`
	// A short summary of the request.
	Text      string    `json:"text" contract:"maxLength=500"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// ApprovalRule is a preset rule that allows a tool call.
type ApprovalRule string

const (
	RuleWorktreeBash  ApprovalRule = "worktreeBash"
	RuleWorktreeEdits ApprovalRule = "worktreeEdits"
	RuleTestsBuilds   ApprovalRule = "testsBuilds"
	RuleAllBash       ApprovalRule = "allBash"
)

// ApprovalRuleList lists the rules in the order of the UI.
var ApprovalRuleList = []ApprovalRule{RuleWorktreeBash, RuleWorktreeEdits, RuleTestsBuilds, RuleAllBash} //nolint:gochecknoglobals // a list that no one writes

func (r ApprovalRule) Title() string {
	switch r {
	case RuleWorktreeBash:
		return "Bash commands in worktree groups"
	case RuleWorktreeEdits:
		return "File edits in worktree groups"
	case RuleTestsBuilds:
		return "Tests and builds everywhere"
	case RuleAllBash:
		return "All Bash commands"
	}
	return string(r)
}

// AskGroup is a group of risky commands that always wait for the user.
type AskGroup string

const (
	GroupPush       AskGroup = "push"
	GroupDeploy     AskGroup = "deploy"
	GroupMerge      AskGroup = "merge"
	GroupDeleteWork AskGroup = "deleteWork"
	GroupSystem     AskGroup = "system"
	GroupSecrets    AskGroup = "secrets"
)

// AskGroupList lists the groups in the order of the UI.
var AskGroupList = []AskGroup{GroupPush, GroupDeploy, GroupMerge, GroupDeleteWork, GroupSystem, GroupSecrets} //nolint:gochecknoglobals // a list that no one writes

func (g AskGroup) Title() string {
	switch g {
	case GroupPush:
		return "Push and release"
	case GroupDeploy:
		return "Deploy"
	case GroupMerge:
		return "Merge"
	case GroupDeleteWork:
		return "Delete work"
	case GroupSystem:
		return "System changes"
	case GroupSecrets:
		return "Secrets"
	}
	return string(g)
}

type ApprovalRules struct {
	WorktreeBash  bool `json:"worktreeBash"`
	WorktreeEdits bool `json:"worktreeEdits"`
	TestsBuilds   bool `json:"testsBuilds"`
	AllBash       bool `json:"allBash"`
}

// On tells if the rule is on. An unknown rule is off.
func (r ApprovalRules) On(rule ApprovalRule) bool {
	switch rule {
	case RuleWorktreeBash:
		return r.WorktreeBash
	case RuleWorktreeEdits:
		return r.WorktreeEdits
	case RuleTestsBuilds:
		return r.TestsBuilds
	case RuleAllBash:
		return r.AllBash
	}
	return false
}

type AlwaysAsk struct {
	Push       bool `json:"push"`
	Deploy     bool `json:"deploy"`
	Merge      bool `json:"merge"`
	DeleteWork bool `json:"deleteWork"`
	System     bool `json:"system"`
	Secrets    bool `json:"secrets"`
}

// On tells if the group always waits for the user. An unknown group does too (the safe side).
func (a AlwaysAsk) On(g AskGroup) bool {
	switch g {
	case GroupPush:
		return a.Push
	case GroupDeploy:
		return a.Deploy
	case GroupMerge:
		return a.Merge
	case GroupDeleteWork:
		return a.DeleteWork
	case GroupSystem:
		return a.System
	case GroupSecrets:
		return a.Secrets
	}
	return true
}

type KeepGoingSettings struct {
	On       bool   `json:"on"`
	AfterSec int    `json:"afterSec"` // 0, 120, 300 or 600
	Reply    string `json:"reply"`
	Limit    int    `json:"limit"` // 0, 1, 3 or 5. 0: no limit
}

// AfterLimitSettings resumes a session after a usage limit of its provider. Contract: approvals.json.
type AfterLimitSettings struct {
	On      bool   `json:"on"`
	WaitSec int    `json:"waitSec"` // 30, 60 or 300
	Text    string `json:"text"`
	Cap     int    `json:"cap"` // 1, 3 or 5
}

// ApprovalSettings is the body of GET and PUT /v1/approvals/settings.
type ApprovalSettings struct {
	Revision    int                 `json:"revision"`
	UpdatedAt   *time.Time          `json:"updatedAt,omitempty"`
	UpdatedBy   string              `json:"updatedBy,omitempty"`
	AutoApprove bool                `json:"autoApprove"`
	Rules       ApprovalRules       `json:"rules"`
	AlwaysAsk   AlwaysAsk           `json:"alwaysAsk"`
	KeepGoing   KeepGoingSettings   `json:"keepGoing"`
	AfterLimit  *AfterLimitSettings `json:"afterLimit,omitempty"`
}

// LimitResume gives AfterLimit, or its defaults when it is nil: on, 60 s, "continue", cap 3.
func (s ApprovalSettings) LimitResume() AfterLimitSettings {
	if s.AfterLimit != nil {
		return *s.AfterLimit
	}
	return AfterLimitSettings{On: true, WaitSec: 60, Text: "continue", Cap: 3}
}

// DefaultApprovalSettings gives the settings of a new install: auto-approve off.
func DefaultApprovalSettings() ApprovalSettings {
	return ApprovalSettings{
		Rules:     ApprovalRules{WorktreeBash: true, WorktreeEdits: true},
		AlwaysAsk: AlwaysAsk{Push: true, Deploy: true, Merge: true, DeleteWork: true, System: true, Secrets: true},
		KeepGoing: KeepGoingSettings{AfterSec: 120, Reply: "Yes, continue.", Limit: 3},
	}
}

// Limits of KeepGoingSettings.Reply.
const MaxKeepGoingReply = 500

// Validate checks the values that the contract limits.
//
//nolint:staticcheck // the user reads these texts
func (s ApprovalSettings) Validate() error {
	k := s.KeepGoing
	switch {
	case !slices.Contains([]int{0, 120, 300, 600}, k.AfterSec):
		return errors.New("keepGoing.afterSec must be 0, 120, 300 or 600.")
	case !slices.Contains([]int{0, 1, 3, 5}, k.Limit):
		return errors.New("keepGoing.limit must be 0, 1, 3 or 5.")
	case k.Reply == "":
		return errors.New("keepGoing.reply must not be empty.")
	case utf8.RuneCountInString(k.Reply) > MaxKeepGoingReply:
		return errors.New("keepGoing.reply must have at most 500 characters.")
	case strings.ContainsAny(k.Reply, "\r\n"):
		return errors.New("keepGoing.reply must be one line.")
	case s.Revision < 0:
		return errors.New("revision must not be negative.")
	}
	if a := s.AfterLimit; a != nil {
		switch {
		case !slices.Contains([]int{30, 60, 300}, a.WaitSec):
			return errors.New("afterLimit.waitSec must be 30, 60 or 300.")
		case !slices.Contains([]int{1, 3, 5}, a.Cap):
			return errors.New("afterLimit.cap must be 1, 3 or 5.")
		case a.Text == "":
			return errors.New("afterLimit.text must not be empty.")
		case utf8.RuneCountInString(a.Text) > MaxKeepGoingReply:
			return errors.New("afterLimit.text must have at most 500 characters.")
		case strings.ContainsAny(a.Text, "\r\n"):
			return errors.New("afterLimit.text must be one line.")
		}
	}
	return nil
}

type KeepGoingState string

const (
	KeepGoingPlanned KeepGoingState = "planned"
	KeepGoingHeld    KeepGoingState = "held"
	KeepGoingStopped KeepGoingState = "stopped"
	KeepGoingSkipped KeepGoingState = "skipped"
)

// KeepGoingReason tells why Keep going does not answer. Open set.
type KeepGoingReason string

const (
	KeepReasonNotGoOn       KeepGoingReason = "notGoOn"
	KeepReasonChoice        KeepGoingReason = "choice"
	KeepReasonOptions       KeepGoingReason = "options"
	KeepReasonInquiry       KeepGoingReason = "inquiry"
	KeepReasonNotAnswerable KeepGoingReason = "notAnswerable"
	KeepReasonHeld          KeepGoingReason = "held"
	KeepReasonLimit         KeepGoingReason = "limit"
	KeepReasonFailed        KeepGoingReason = "failed"
)

// KeepGoingPlan is DaemonQuestion.KeepGoing.
type KeepGoingPlan struct {
	State    KeepGoingState  `json:"state"`
	AnswerAt *time.Time      `json:"answerAt,omitempty"`
	Reply    string          `json:"reply,omitempty"`
	InRow    int             `json:"inRow,omitempty"`
	Limit    int             `json:"limit,omitempty"`
	Reason   KeepGoingReason `json:"reason,omitempty"`
}

// SessionAuto is DaemonSession.Auto.
type SessionAuto struct {
	KeepGoing bool `json:"keepGoing"`
	Allowed   int  `json:"allowed"`
	Answered  int  `json:"answered"`
	InRow     int  `json:"inRow"`
}

// KeepGoingSwitch is the body of PUT /v1/sessions/{id}/keep-going.
type KeepGoingSwitch struct {
	On bool `json:"on"`
}

// ApprovalVerdict is the answer of the check in the hook. Not in the contract.
type ApprovalVerdict string

const (
	VerdictAllowed ApprovalVerdict = "allowed"
	VerdictHeld    ApprovalVerdict = "held"
)

// HookApproval is what the hook reports about one check. Not in the contract.
type HookApproval struct {
	Verdict   ApprovalVerdict `json:"verdict"`
	Rule      ApprovalRule    `json:"rule,omitempty"`
	Group     AskGroup        `json:"group,omitempty"`
	AgentType string          `json:"agentType,omitempty"`
}

// Allowed tells if a rule allowed the call.
func (a *HookApproval) Allowed() bool { return a != nil && a.Verdict == VerdictAllowed }

// ApprovalActivity is the body of GET /v1/approvals/activity.
type ApprovalActivity struct {
	Since    time.Time            `json:"since"`
	Counts   map[ApprovalRule]int `json:"counts"`
	Answered int                  `json:"answered"`
	Recent   []event.Record       `json:"recent"` // newest first
}

// ApprovalRequest is one tool call that waits for the approval check in the hook.
type ApprovalRequest struct {
	Session, Cwd, ToolName, AgentType string
	ToolInput                         json.RawMessage
	Getenv                            func(string) string
}
