package checks

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The Verify kinds. Contract: verify-run.json.
const (
	KindVerifyRunEnded           = "verify.run.ended"
	KindVerifyRunStalled         = "verify.run.stalled"
	KindVerifyStatusPosted       = "verify.status.posted"
	KindVerifyToolchainInstalled = "verify.toolchain.installed"
	KindVerifyDepsInstalled      = "verify.deps.installed"
	KindVerifyFindingOpened      = "verify.finding.opened"
	KindVerifyFindingChanged     = "verify.finding.changed"
	KindVerifyMapChanged         = "verify.map.changed"
)

// The Verify broker and ledger types. Contract: verify-run.json.

type VerifyRunState string

const (
	VerifyQueued    VerifyRunState = "queued"
	VerifyRunning   VerifyRunState = "running"
	VerifyPassed    VerifyRunState = "passed"
	VerifyFailed    VerifyRunState = "failed"
	VerifyCancelled VerifyRunState = "cancelled"
	VerifyTimedOut  VerifyRunState = "timedOut"
	VerifyError     VerifyRunState = "error"
)

// Done is true when the run has ended. Only VerifyPassed can answer a later request from the cache.
func (s VerifyRunState) Done() bool { return s != VerifyQueued && s != VerifyRunning }

// VerifyAnswer tells how one request got its result.
type VerifyAnswer string

const (
	VerifyRan    VerifyAnswer = "ran"
	VerifyShared VerifyAnswer = "shared"
	VerifyCached VerifyAnswer = "cached"
)

type VerifyToolchain struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Source is mise, settings, go.mod, go.work or .xcode-version when a file of the repo or the repo settings pin the version.
	Source string `json:"source,omitempty"`
}

// PinSourceSettings is the source of a pin from the Verify repo settings.
const PinSourceSettings = "settings"

var exactVersion = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// IsExactVersion is true for x.y.z.
func IsExactVersion(v string) bool { return exactVersion.MatchString(v) }

// ParseVerifyPin reads TOOL@VERSION. It cuts at the last "@", so npm:@biomejs/biome@1.9.4 works.
func ParseVerifyPin(s string) (VerifyToolchain, error) {
	i := strings.LastIndex(s, "@")
	name, version := "", ""
	if i >= 0 {
		name, version = s[:i], s[i+1:]
	}
	if name == "" || version == "" || strings.ContainsAny(s, " \t\r\n") {
		return VerifyToolchain{}, fmt.Errorf("Give the pin as TOOL@VERSION, not %q.", s) //nolint:staticcheck // a person reads the text
	}
	if !IsExactVersion(version) {
		return VerifyToolchain{}, fmt.Errorf("The pin %q needs an exact version, such as golangci-lint@2.14.0.", s) //nolint:staticcheck // a person reads the text
	}
	// Verify reads these toolchains from the machine, not from mise.
	if slices.Contains([]string{"daemon", "packageManager", "xcodebuild"}, name) {
		return VerifyToolchain{}, fmt.Errorf("Verify cannot pin %s.", name) //nolint:staticcheck // a person reads the text
	}
	return VerifyToolchain{Name: name, Version: version, Source: PinSourceSettings}, nil
}

type VerifyAnswers struct {
	Ran    int `json:"ran"`
	Shared int `json:"shared"`
	Cached int `json:"cached"`
}

// VerifyRun is one run of a test command. Command is on home and loopback answers only.
type VerifyRun struct {
	ID          string            `json:"id"`
	Key         string            `json:"key"`
	Repo        string            `json:"repo"`
	Dir         string            `json:"dir,omitempty"`  // the folder on the machine that runs it
	Path        string            `json:"path,omitempty"` // the folder from the repo root; "" for the root
	Command     string            `json:"command,omitempty"`
	Tool        string            `json:"tool"`
	Tree        string            `json:"tree,omitempty"`
	Head        string            `json:"head,omitempty"`
	Clean       bool              `json:"clean,omitempty"`
	Full        bool              `json:"full"`
	Machine     string            `json:"machine"`
	Requester   string            `json:"requester"`
	Session     string            `json:"session,omitempty"`
	Item        string            `json:"item,omitempty"`
	State       VerifyRunState    `json:"state"`
	QueuedAt    time.Time         `json:"queuedAt"`
	StartedAt   *time.Time        `json:"startedAt,omitempty"`
	EndedAt     *time.Time        `json:"endedAt,omitempty"`
	DurationMs  int64             `json:"durationMs,omitempty"`
	Exit        *int              `json:"exit,omitempty"`
	FailedTests []string          `json:"failedTests,omitempty"`
	Waiters     int               `json:"waiters,omitempty"`
	Answers     *VerifyAnswers    `json:"answers,omitempty"`
	Toolchains  []VerifyToolchain `json:"toolchains,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	Selection   *VerifySelection  `json:"selection,omitempty"`
	EnvFault    string            `json:"envFault,omitempty"` // set by the machine that gave a placed run back to its requester
	Stall       *VerifyStall      `json:"stall,omitempty"`    // only while the state is running
	Spans       []VerifySpan      `json:"spans,omitempty"`    // not in lists and frames
	UsualMs     int64             `json:"usualMs,omitempty"`  // the median of the last passes of the same command
	FromDir     string            `json:"fromDir,omitempty"`  // the folder of the request, when another machine ran it
}

// VerifySpan is one part of a run that its output names: a package, a file or a suite.
type VerifySpan struct {
	Name       string     `json:"name"`
	State      string     `json:"state"` // SpanRunning, SpanPassed, SpanCached, SpanFailed or SpanSkipped
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	DurationMs int64      `json:"durationMs,omitempty"`
}

// The states of a VerifySpan.
const (
	SpanRunning = "running"
	SpanPassed  = "passed"
	SpanCached  = "cached"
	SpanFailed  = "failed"
	SpanSkipped = "skipped"
)

// VerifyMachines is the answer of GET /v1/verify/machines.
type VerifyMachines struct {
	Machines []VerifyMachine `json:"machines"`
}

// VerifyMachine is one machine and its load. A machine that does not answer has no load.
type VerifyMachine struct {
	Machine string      `json:"machine"`
	Online  bool        `json:"online"`
	Load    *VerifyLoad `json:"load,omitempty"`
}

// VerifyAgain is the body of POST /v1/verify/runs/{id}/again.
type VerifyAgain struct {
	Fresh bool `json:"fresh,omitempty"`
	Full  bool `json:"full,omitempty"`
}

// VerifyStall marks a running run with no output and no CPU time for a time. The machine that runs the command sets it.
type VerifyStall struct {
	Since        time.Time `json:"since"` // the last output or CPU time of the command
	Hint         string    `json:"hint"`
	ScreenLocked bool      `json:"screenLocked,omitempty"` // macOS: the screen was locked at the last check
}

// Equal compares two marks. Two nil marks are equal.
func (s *VerifyStall) Equal(o *VerifyStall) bool {
	if s == nil || o == nil {
		return s == o
	}
	return s.Since.Equal(o.Since) && s.Hint == o.Hint && s.ScreenLocked == o.ScreenLocked
}

// Stalled tells if the run is running and has a stall mark. A reader ignores the mark for another state.
func (r VerifyRun) Stalled() bool { return r.State == VerifyRunning && r.Stall != nil }

// The causes of a hand back (VerifyRun.EnvFault).
const (
	EnvFaultPrepare   = "prepare"
	EnvFaultToolchain = "toolchain"
	EnvFaultDeps      = "deps"
	EnvFaultTool      = "tool"
	EnvFaultExit      = "exit"
)

// Summary gives a copy with no Command, for answers to other members.
func (r VerifyRun) Summary() VerifyRun {
	r.Command = ""
	return r
}

// VerifyRequest is the body of POST /v1/verify. Env is for loopback only and is never stored.
type VerifyRequest struct {
	Argv    []string          `json:"argv"`
	Dir     string            `json:"dir"`
	Env     map[string]string `json:"env,omitempty"`
	Full    bool              `json:"full,omitempty"`
	Fresh   bool              `json:"fresh,omitempty"`
	Session string            `json:"session,omitempty"`
	Harness string            `json:"harness,omitempty"`
	Item    string            `json:"item,omitempty"` // the ticket of the session, from the ticket ledger
}

type VerifyRunAnswer struct {
	Run    VerifyRun    `json:"run"`
	Answer VerifyAnswer `json:"answer"`
	Waiter string       `json:"waiter"`
}

type VerifyRunsPage struct {
	Runs []VerifyRun `json:"runs"`
	Next string      `json:"next,omitempty"`
}

// VerifyLog is the log of a run from a byte offset.
type VerifyLog struct {
	Run   string       `json:"run"`
	Data  string       `json:"data"`
	Next  int64        `json:"next"`
	Done  bool         `json:"done"`
	Spans []VerifySpan `json:"spans,omitempty"` // the parts that changed after the offset of the request
}

type VerifyLoad struct {
	Machine    string            `json:"machine"`
	Slots      int               `json:"slots"`
	Running    int               `json:"running"`
	Queued     int               `json:"queued"`
	TakeRemote bool              `json:"takeRemote"`
	Toolchains []VerifyToolchain `json:"toolchains,omitempty"`
	Warm       []string          `json:"warm,omitempty"`     // owner/name of the repos with a slot checkout
	Installs   []string          `json:"installs,omitempty"` // the managers that can install a pinned toolchain here: mise, go
}

// VerifyMachineSettings is the Verify setting of one machine.
type VerifyMachineSettings struct {
	Slots      int  `json:"slots"`
	TakeRemote bool `json:"takeRemote"`
}

// VerifyPlace tells which runs go to other machines.
type VerifyPlace string

const (
	VerifyPlaceHeavy VerifyPlace = "heavy"
	VerifyPlaceAll   VerifyPlace = "all"
	VerifyPlaceNone  VerifyPlace = "none"
)

// VerifyPlacement is the Verify placement of the group. Home keeps it. An empty Order keeps the old sort.
type VerifyPlacement struct {
	Order     []string    `json:"order"`
	Place     VerifyPlace `json:"place"`
	UpdatedAt *time.Time  `json:"updatedAt,omitempty"`
	UpdatedBy string      `json:"updatedBy,omitempty"` // the machine of the change
}

// VerifyClaim is the request of a machine to the home ledger.
type VerifyClaim struct {
	Key     string `json:"key"`
	Repo    string `json:"repo"`
	Machine string `json:"machine"`
	Tree    string `json:"tree,omitempty"`
	Full    bool   `json:"full,omitempty"`
	Fresh   bool   `json:"fresh,omitempty"`
}

type VerifyClaimState string

const (
	VerifyClaimCached  VerifyClaimState = "cached"
	VerifyClaimRunning VerifyClaimState = "running"
	VerifyClaimClaimed VerifyClaimState = "claimed"
)

type VerifyClaimAnswer struct {
	State     VerifyClaimState `json:"state"`
	Run       *VerifyRun       `json:"run,omitempty"`
	Placement *VerifyPlacement `json:"placement,omitempty"` // only for claimed. An old home sends none.
}

// VerifyRemote is what a requester sends to the machine that runs the test.
type VerifyRemote struct {
	Run   VerifyRun          `json:"run"`
	Argv  []string           `json:"argv"`
	Env   map[string]string  `json:"env,omitempty"` // only the listed names
	Head  string             `json:"head"`          // the commit on the hidden ref
	Files bool               `json:"files,omitempty"`
	Path  string             `json:"path,omitempty"` // the folder of the main repo in the slot; only for a run with links
	Links []VerifyRemoteLink `json:"links,omitempty"`
	// Base is the default branch of the repo, and BaseHead its tip on refs/oversire/verify/<key>-base. Both or none.
	Base     string `json:"base,omitempty"`
	BaseHead string `json:"baseHead,omitempty"`
	// Prepare is the prepare command of the repo. The target runs it in the main checkout after the installs. Fresh runs it again.
	Prepare string `json:"prepare,omitempty"`
	Fresh   bool   `json:"fresh,omitempty"`
}

// VerifyRemoteLink is a linked repo of a run on another machine. Link n (from 1) has its commit on refs/oversire/verify/<key>-<n>.
type VerifyRemoteLink struct {
	Repo  string `json:"repo"`
	Path  string `json:"path"` // the folder in the slot
	Head  string `json:"head"`
	Files bool   `json:"files,omitempty"`
	// Base and BaseHead are the default branch of the link and its tip on refs/oversire/verify/<key>-<n>-base. Both or none.
	Base     string `json:"base,omitempty"`
	BaseHead string `json:"baseHead,omitempty"`
}

type VerifyPushCheck string

const (
	PushCheckWarn  VerifyPushCheck = "warn"
	PushCheckBlock VerifyPushCheck = "block"
	PushCheckOff   VerifyPushCheck = "off"
)

// VerifyJobCover is a CI job that the local commands cover. Each command is [<path>:]<command line>.
// No command: one full pass of the repo on the tree covers the job. The job * with a workflow is all jobs of the workflow.
type VerifyJobCover struct {
	Workflow string   `json:"workflow,omitempty"`
	Job      string   `json:"job"`
	Commands []string `json:"commands"`
}

// Name is <job> in the commit status oversire/verify/<job>: the job, or the workflow for the job *.
func (j VerifyJobCover) Name() string {
	if j.Job == "*" {
		return j.Workflow
	}
	return j.Job
}

// VerifyRepoSettings is the Verify setting of one repo. A repo with no record has PushCheckWarn.
type VerifyRepoSettings struct {
	Repo      string           `json:"repo"`
	PushCheck VerifyPushCheck  `json:"pushCheck"`
	Jobs      []VerifyJobCover `json:"jobs"`
	Env       []string         `json:"env,omitempty"`   // the names of env vars in the key
	Links     []string         `json:"links,omitempty"` // extra linked repos: owner/name or ../path
	RunOn     string           `json:"runOn,omitempty"`
	Prepare   string           `json:"prepare,omitempty"`  // a shell command that a member runs in the main checkout after the lockfiles install
	Pins      []string         `json:"pins,omitempty"`     // tool@version with an exact version, installed with mise
	Wrappers  []string         `json:"wrappers,omitempty"` // test scripts of the repo, as paths from the repo root
	UpdatedAt *time.Time       `json:"updatedAt,omitempty"`
	OS        []string         `json:"os,omitempty"` // mac, linux, windows: the systems on which a pass counts for all of them
}

// ParseVerifyOS gives the systems sorted, with no duplicates. any is all of them.
func ParseVerifyOS(names []string) ([]string, error) {
	var out []string
	for _, n := range names {
		switch n {
		case "any":
			out = append(out, "linux", "mac", "windows")
		case "linux", "mac", "windows":
			out = append(out, n)
		default:
			return nil, fmt.Errorf("The system %q is not known. Use any, mac, linux or windows.", n) //nolint:staticcheck // a person reads the text
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// VerifyOSName gives the name of a GOOS in a system list.
func VerifyOSName(goos string) string {
	if goos == "darwin" {
		return "mac"
	}
	return goos
}

// VerifyPushCheckAnswer is the answer to the pre-push hook.
type VerifyPushCheckAnswer struct {
	Mode    VerifyPushCheck `json:"mode"`
	Covered bool            `json:"covered"`
	Missing []string        `json:"missing,omitempty"` // the jobs with no pass
	Runs    []string        `json:"runs,omitempty"`    // the passes that cover
}

// VerifyStatus is a record of a posted commit status.
type VerifyStatus struct {
	Repo    string    `json:"repo"`
	SHA     string    `json:"sha"`
	Tree    string    `json:"tree,omitempty"`
	Job     string    `json:"job"`
	State   string    `json:"state"` // success
	Run     string    `json:"run"`
	Machine string    `json:"machine,omitempty"`
	At      time.Time `json:"at"`
}

type VerifyStatusesPage struct {
	Statuses []VerifyStatus `json:"statuses"`
}

// The modes of a selection.
const (
	SelectOff    = "off"    // no selection: the whole tree is the key
	SelectCached = "cached" // all units passed before
	SelectSome   = "some"   // only some units run
	SelectAll    = "all"    // all units run
	SelectFull   = "full"   // --full or --fresh
)

// The states of a unit in a selection.
const (
	UnitRun     = "run"
	UnitCached  = "cached"
	UnitPassed  = "passed"
	UnitFailed  = "failed"
	UnitSuspect = "suspect"
)

// VerifySelection is the tests that a test map selected for a request.
type VerifySelection struct {
	Mode     string      `json:"mode"`
	Reason   string      `json:"reason,omitempty"`
	Suite    string      `json:"suite,omitempty"`
	Revision int         `json:"revision,omitempty"`
	Argv     []string    `json:"argv,omitempty"`
	RunKey   string      `json:"runKey,omitempty"`
	Units    []UnitState `json:"units,omitempty"`
	Unmapped int         `json:"unmapped,omitempty"`
}

type UnitState struct {
	Name        string     `json:"name"`
	Key         string     `json:"key"`
	State       string     `json:"state"`
	PassAt      *time.Time `json:"passAt,omitempty"`
	PassMachine string     `json:"passMachine,omitempty"`
}

// The Verify stats of the Insights page. Contract: verify-stats.json.

// VerifyCounts is the request counts of one period.
type VerifyCounts struct {
	Requests      int     `json:"requests"`
	Ran           int     `json:"ran"`
	Cached        int     `json:"cached"`
	Shared        int     `json:"shared"`
	CIJobsCovered *int    `json:"ciJobsCovered,omitempty"`
	SavedSeconds  float64 `json:"savedSeconds"`
}

type VerifySlots struct {
	Machine string  `json:"machine"`
	Used    float64 `json:"used"`
	Total   int     `json:"total"`
}

type VerifyWaits struct {
	MedianSeconds  float64    `json:"medianSeconds"`
	P90Seconds     float64    `json:"p90Seconds"`
	Over5Min       int        `json:"over5min"`
	PeakQueue      int        `json:"peakQueue"`
	PeakAt         *time.Time `json:"peakAt,omitempty"`
	MemoryPressure string     `json:"memoryPressure,omitempty"`
}

type VerifyRepoStats struct {
	Repo          string  `json:"repo"`
	Requests      int     `json:"requests"`
	CachedRate    float64 `json:"cachedRate"`
	MedianSeconds float64 `json:"medianSeconds"`
	Selected      *int    `json:"selected,omitempty"`
	Targets       *int    `json:"targets,omitempty"`
	MapKind       string  `json:"mapKind,omitempty"`
	MapState      string  `json:"mapState,omitempty"`
}

// VerifyStats is the body of GET /v1/verify/stats.
type VerifyStats struct {
	Days  int       `json:"days"`
	Org   string    `json:"org,omitempty"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	VerifyCounts
	Previous VerifyCounts      `json:"previous"`
	Slots    []VerifySlots     `json:"slots"`
	ByHour   []int             `json:"byHour"`
	Waits    VerifyWaits       `json:"waits"`
	Repos    []VerifyRepoStats `json:"repos"`
	// Bypass is nil when the daemon has no events table.
	Bypass *VerifyBypass `json:"bypass,omitempty"`
}

// VerifyBypassCounts are the test and build commands of the agents. Local includes Escapes.
type VerifyBypassCounts struct {
	Turns       int `json:"turns"`
	UnseenTurns int `json:"unseenTurns"`
	Verified    int `json:"verified"`
	Local       int `json:"local"`
	Escapes     int `json:"escapes"`
	Refused     int `json:"refused"`
	// HookBypasses counts the git commands that skip the git hooks.
	HookBypasses int `json:"hookBypasses,omitempty"`
}

// Add adds the counts of o.
func (c *VerifyBypassCounts) Add(o VerifyBypassCounts) {
	c.Turns += o.Turns
	c.UnseenTurns += o.UnseenTurns
	c.Verified += o.Verified
	c.Local += o.Local
	c.Escapes += o.Escapes
	c.Refused += o.Refused
	c.HookBypasses += o.HookBypasses
}

// VerifyBypassRow is the counts of one agent (harness/model) or one repo. An empty name is no repo.
type VerifyBypassRow struct {
	Name string `json:"name"`
	VerifyBypassCounts
}

// VerifyBypass is the use of Verify by the agents, from the turn.ended rows of the period.
type VerifyBypass struct {
	VerifyBypassCounts
	Agents []VerifyBypassRow `json:"agents"`
	Repos  []VerifyBypassRow `json:"repos"`
}
