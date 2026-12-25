package settings

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/wire"
)

// Settings is the typed view of the settings. It holds only the keys that Go code reads.
type Settings struct {
	Repos    ReposSettings
	CI       CISettings
	Projects ProjectsSettings
	Linking  poll.LinkRules
	Agents   AgentsSettings
	AIJobs   AIJobsSettings
	Sessions SessionsSettings
	Engine   EngineSettings
	Snap     SnapSettings
	Notices  wire.NoticeSettings
	Backup   BackupSettings
}

type ReposSettings struct {
	Repos []string `json:"repos"`
	Orgs  []string `json:"orgs"`
}

type CISettings struct {
	RunsPerRepo int `json:"runsPerRepo"`
}

type ProjectsSettings struct {
	PollMinutes     int                        `json:"pollMinutes"`
	ItemsPerProject int                        `json:"itemsPerProject"`
	Settings        map[string]ProjectSettings `json:"settings"` // by upper-case project identifier
	Picked          []string                   `json:"picked"`   // as account/project id, the first wins a key
	AllOf           []string                   `json:"allOf"`    // tracker accounts with all their projects
	Orca            OrcaSettings               `json:"orca"`
	Runtime         RuntimeSettings            `json:"runtime"`
	Capture         CaptureSettings            `json:"capture"`

	ReopenOpenParents bool `json:"reopenOpenParents"` // the parent guard
}

// OrcaSettings holds the workspace folders by provider:account/project id. A folder here wins over orcaRoot.
type OrcaSettings struct {
	Roots map[string]string `json:"roots"`
}

// CaptureSettings holds the choices of the New session dialog. The hotkeys of the app are not read.
type CaptureSettings struct {
	Session struct {
		Intake   bool `json:"intake"`   // the default of the intake choice
		MaxBytes int  `json:"maxBytes"` // the limit of the files of a session with no intake item
	} `json:"session"`
}

// RuntimeSettings holds the agents and the runbooks of the runtime settings that the daemon reads.
type RuntimeSettings struct {
	Agent    string                     `json:"agent"`  // the default agent
	Prompt   string                     `json:"prompt"` // the first message of a Work session
	Commands map[string]string          `json:"commands"`
	Profiles map[string]json.RawMessage `json:"profiles"`
	// Runbooks is nil when the settings have no list yet.
	Runbooks        []wire.Runbook `json:"runbooks"`
	FixRunbookAdded bool           `json:"fixRunbookAdded"`
	// The first message of a new session with an intake item, and of one with files and no item.
	SessionIntakePrompt string `json:"sessionIntakePrompt"`
	SessionFilesPrompt  string `json:"sessionFilesPrompt"`
	// The first message of a session on the screenshots of a snap basket.
	SnapPrompt string `json:"snapPrompt"`
}

// BackupSettings is the backup of the tickets of the home.
type BackupSettings struct {
	Folder   string `json:"folder"`   // an absolute path; "" is no backup
	KeepDays int    `json:"keepDays"` // days that each copy stays
}

// SnapSettings is the Snap basket.
type SnapSettings struct {
	KeepDays int             `json:"keepDays"` // days that a sent basket stays: 7, 30 or 90
	SendMode wire.SnapTarget `json:"sendMode"` // the target of a send with none: intake or agent
}

type AgentsSettings struct {
	AIMode       string   `json:"aiMode"` // off, ask or auto
	QuietMinutes float64  `json:"quietMinutes"`
	CI           CIRights `json:"ci"`
	PR           PRRights `json:"pr"`
	// Enhance of intake items (OVERSIRE-1287).
	EnhanceVague  bool   `json:"enhanceVague"`
	IntakePrompt  string `json:"intakePrompt"`
	IntakeScratch bool   `json:"intakeScratch"`
	// Groom (OVERSIRE-1286).
	GroomPrompt string `json:"groomPrompt"`
	// The work queue (OVERSIRE-1273).
	Slots      map[string]int    `json:"slots"` // by project store key
	StartLabel string            `json:"startLabel"`
	BotUser    string            `json:"botUser"`
	WriteBack  WriteBackSettings `json:"writeBack"`
	Cleanup    CleanupSettings   `json:"cleanup"`
}

// CleanupSettings holds the automatic clean up of finished items.
type CleanupSettings struct {
	Auto        bool `json:"auto"`
	WaitMinutes int  `json:"waitMinutes"` // after the item is finished
	OnlyOurs    bool `json:"onlyOurs"`    // only items with a session that OverSire started
	RunHooks    bool `json:"runHooks"`    // orca worktree rm --run-hooks
}

// WriteBackSettings holds the switches of the write-back to the tracker.
type WriteBackSettings struct {
	Enabled        bool `json:"enabled"`
	Links          bool `json:"links"`
	Labels         bool `json:"labels"`
	Block          bool `json:"block"`
	MoveToReview   bool `json:"moveToReview"`
	SessionComment bool `json:"sessionComment"`
}

// AIJobsSettings holds the switches of the AI jobs that the daemon reads.
type AIJobsSettings struct {
	CIExplain      bool `json:"ciExplain"`
	Flaky          bool `json:"flaky"` // run a new failure of a flaky workflow one time again
	Digest         bool `json:"digest"`
	DigestHour     int  `json:"digestHour"`
	AgentChecks    bool `json:"agentChecks"`
	IntakeAgent    bool `json:"intakeAgent"` // the Enhance agent is on
	SessionSummary bool `json:"sessionSummary"`
}

type CIRights struct {
	Cancel  bool `json:"cancel"`
	Approve bool `json:"approve"`
}

type PRRights struct {
	Comment      bool `json:"comment"`
	Review       bool `json:"review"`
	Merge        bool `json:"merge"`
	Close        bool `json:"close"`
	DeleteBranch bool `json:"deleteBranch"`
}

type SessionsSettings struct {
	Sessions string `json:"sessions"` // empty: the home runs the sessions
}

// EngineSettings is the AI engine. The clients do not get it in the settings doc.
type EngineSettings struct {
	Engine        string `json:"engine"`
	CLIHarness    string `json:"cliHarness"`
	CLIModel      string `json:"cliModel"`
	CLIEffort     string `json:"cliEffort"`
	CLILimitPause int    `json:"cliLimitPause"`
	Fallback      string `json:"fallback"`
	Format        string `json:"format"`
	BaseURL       string `json:"baseURL"`
	Model         string `json:"model"`
	Effort        string `json:"effort"`
	MaxTokens     int    `json:"maxTokens"`
	ExtraContext  string `json:"extraContext"`
	Enabled       bool   `json:"enabled"`
}

// DefaultRunbooks gives the runbooks of a new home: Plan, Ship and Fix.
func DefaultRunbooks() []wire.Runbook {
	var p ProjectsSettings
	// The embedded defaults always decode.
	_ = json.Unmarshal(canon(defaultOf(Projects)), &p)
	return p.Runtime.Runbooks
}

// Project gives the settings of one project by its identifier.
func (s Settings) Project(identifier string) ProjectSettings {
	return s.Projects.Settings[strings.ToUpper(identifier)]
}

// ItemNotices gives the item notices of a project: the ones of all projects, with the override of the project.
func (s Settings) ItemNotices(identifier string) wire.ItemNotices {
	out := s.Notices.Items
	if raw := s.Project(identifier).Notifications; len(raw) > 0 {
		_ = json.Unmarshal(raw, &out) // a switch that does not decode keeps the value of all projects
	}
	return out
}

// ProjectsOfRepo gives the identifiers of the projects with a GitHub link to repo or to its owner, with no case.
func (s Settings) ProjectsOfRepo(repo string) []string {
	owner, _, _ := strings.Cut(repo, "/")
	var out []string
	for id, p := range s.Projects.Settings {
		if slices.ContainsFunc(p.GitHub, func(l string) bool { return strings.EqualFold(l, repo) || strings.EqualFold(l, owner) }) {
			out = append(out, id)
		}
	}
	return out
}
