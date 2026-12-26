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

// A preset rule. worktreeBash: Bash commands in worktree groups. worktreeEdits: file edits in worktree groups.
// testsBuilds: tests and builds everywhere. allBash: all Bash commands.
//
//contract:approvals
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

// A group of risky commands that always wait for the user when the group is on. push: push and release (also npm
// publish and cargo publish). deploy. merge. deleteWork: delete work. system: system changes. secrets.
//
//contract:approvals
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
	On bool `json:"on"`
	// The delay before the reply.
	AfterSec int `json:"afterSec" contract:"enum=0|120|300|600"` // 0, 120, 300 or 600
	// The text that the daemon sends. One line.
	Reply string `json:"reply" contract:"minLength=1 maxLength=500 pattern=^[^\\n\\r]+$"`
	// The replies in a row. 0: no limit.
	Limit int `json:"limit" contract:"enum=0|1|3|5"` // 0, 1, 3 or 5. 0: no limit
}

// Resume a session after a usage limit of its provider.
//
//contract:approvals
type AfterLimitSettings struct {
	On bool `json:"on"`
	// The wait after the reset.
	WaitSec int `json:"waitSec" contract:"enum=30|60|300"` // 30, 60 or 300
	// The text that the daemon sends. One line.
	Text string `json:"text" contract:"minLength=1 maxLength=500 pattern=^[^\\n\\r]+$"`
	// The resumes in a row.
	Cap int `json:"cap" contract:"enum=1|3|5"` // 1, 3 or 5
}

// The body of GET and PUT /v1/approvals/settings. The defaults: autoApprove false; worktreeBash and worktreeEdits
// on, testsBuilds and allBash off; all alwaysAsk groups on; keepGoing off, afterSec 120, reply "Yes, continue.",
// limit 3; afterLimit on, waitSec 60, text "continue", cap 3. A PUT with an old revision gives 409 with the
// current settings.
//
//contract:approvals
type ApprovalSettings struct {
	// Grows with each change. A PUT must send the revision that it read.
	Revision  int        `json:"revision" contract:"minimum=0"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
	// Who made the last change, for example app@mbp or cli.
	UpdatedBy string `json:"updatedBy,omitempty"`
	// The master switch.
	AutoApprove bool              `json:"autoApprove"`
	Rules       ApprovalRules     `json:"rules"`
	AlwaysAsk   AlwaysAsk         `json:"alwaysAsk"`
	KeepGoing   KeepGoingSettings `json:"keepGoing"`
	// Resume a session after a usage limit. Absent: the defaults on, waitSec 60, text "continue", cap 3.
	AfterLimit *AfterLimitSettings `json:"afterLimit,omitempty"`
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

// The Keep going plan of one open question. planned: the daemon answers at answerAt. held: the user pressed Wait
// for me. stopped: the limit of replies in a row is reached. skipped: Keep going does not answer this question,
// see reason.
//
//contract:daemon
type KeepGoingPlan struct {
	State KeepGoingState `json:"state"`
	// Only with planned.
	AnswerAt *time.Time `json:"answerAt,omitempty"`
	// The text that the daemon sends.
	Reply string `json:"reply,omitempty"`
	// The replies in a row before this question.
	InRow int `json:"inRow,omitempty" contract:"minimum=0"`
	// The limit of replies in a row. 0: no limit.
	Limit int `json:"limit,omitempty" contract:"minimum=0"`
	// Why Keep going does not answer. Open set: notGoOn, choice, options, inquiry, notAnswerable, held, limit,
	// failed. inquiry: the last prompt of the user was a question, so the offer at the end is a new proposal. A
	// reader keeps a value that it does not know.
	Reason KeepGoingReason `json:"reason,omitempty" contract:"open minLength=1"`
}

// The automatic answers of one session. Counts are for the life of the session.
//
//contract:daemon
type SessionAuto struct {
	// False: the session switch is off, and Keep going does not answer for this session.
	KeepGoing bool `json:"keepGoing"`
	// The tool calls that a rule allowed.
	Allowed int `json:"allowed" contract:"minimum=0 optional"`
	// The Keep going replies sent.
	Answered int `json:"answered" contract:"minimum=0 optional"`
	// The Keep going replies in a row, with no answer of the user between them.
	InRow int `json:"inRow" contract:"minimum=0 optional"`
}

// The body of PUT /v1/sessions/{id}/keep-going. The answer is a SessionAuto (daemon.json).
//
//contract:approvals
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

// The body of GET /v1/approvals/activity?since=&limit=.
//
//contract:approvals
type ApprovalActivity struct {
	Since time.Time `json:"since"`
	// The tool calls that each rule allowed since `since`.
	Counts map[ApprovalRule]int `json:"counts" contract:"keys.ref=ApprovalRule values.minimum=0"`
	// The Keep going replies since `since`.
	Answered int `json:"answered" contract:"minimum=0 optional"`
	// The latest rows of the four kinds, newest first.
	Recent []event.Record `json:"recent" contract:"maxItems=50"`
}

// ApprovalRequest is one tool call that waits for the approval check in the hook.
type ApprovalRequest struct {
	Session, Cwd, ToolName, AgentType string
	ToolInput                         json.RawMessage
	Getenv                            func(string) string
}
