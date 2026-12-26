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

// queued and running are open. The other states are final. Only passed can answer a later request from the cache.
//
//contract:verify-run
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

// How one request got its result.
//
//contract:verify-run
type VerifyAnswer string

const (
	VerifyRan    VerifyAnswer = "ran"
	VerifyShared VerifyAnswer = "shared"
	VerifyCached VerifyAnswer = "cached"
)

// A toolchain that is in the key.
//
//contract:verify-run
type VerifyToolchain struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// mise, settings, go.mod, go.work or .xcode-version when a file of the repo or the repo settings pin the
	// version.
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
	Ran    int `json:"ran" contract:"minimum=0"`
	Shared int `json:"shared" contract:"minimum=0"`
	Cached int `json:"cached" contract:"minimum=0"`
}

// One run of a test command on a machine, a record of the ledger on the group home. command is on home and
// loopback answers only. An answer to another member drops it. The event rows carry no command line and no output.
//
//contract:verify-run
type VerifyRun struct {
	ID string `json:"id" contract:"pattern=^vr_[0-9a-f]{16}$"`
	// The sha256 of the input.
	Key string `json:"key" contract:"pattern=^[0-9a-f]{64}$"`
	// owner/name, or the folder name when the repo has no remote.
	Repo string `json:"repo"`
	// The folder of the command on the machine that runs it.
	Dir string `json:"dir,omitempty"`
	// The folder of the command from the repo root, with / between the parts. Absent for the root. CI attestation
	// matches it with the folder of a job command.
	Path string `json:"path,omitempty"`
	// The command line. Home and loopback answers only.
	Command string `json:"command,omitempty"`
	// The first words that name the tool, for example go test.
	Tool string `json:"tool"`
	// The tree ID of the input.
	Tree string `json:"tree,omitempty"`
	// The HEAD commit.
	Head string `json:"head,omitempty"`
	// No uncommitted change.
	Clean bool `json:"clean,omitempty"`
	// No test selection.
	Full bool `json:"full"`
	// The machine that ran or runs it.
	Machine string `json:"machine"`
	// The machine that asked first.
	Requester string `json:"requester"`
	// The OverSire session id.
	Session     string         `json:"session,omitempty"`
	Item        string         `json:"item,omitempty"`
	State       VerifyRunState `json:"state"`
	QueuedAt    time.Time      `json:"queuedAt"`
	StartedAt   *time.Time     `json:"startedAt,omitempty"`
	EndedAt     *time.Time     `json:"endedAt,omitempty"`
	DurationMs  int64          `json:"durationMs,omitempty" contract:"minimum=0"`
	Exit        *int           `json:"exit,omitempty"`
	FailedTests []string       `json:"failedTests,omitempty" contract:"maxItems=200"`
	Waiters     int            `json:"waiters,omitempty" contract:"minimum=0"`
	// How many requests each answer type gave.
	Answers    *VerifyAnswers    `json:"answers,omitempty"`
	Toolchains []VerifyToolchain `json:"toolchains,omitempty"`
	// The text for error and timedOut.
	Reason    string           `json:"reason,omitempty"`
	Selection *VerifySelection `json:"selection,omitempty"`
	// Set by the machine that gave a placed run back to its requester.
	EnvFault string `json:"envFault,omitempty" contract:"enum=prepare|toolchain|deps|tool|exit"`
	// Only while state is running. A reader ignores it for another state.
	Stall *VerifyStall `json:"stall,omitempty"`
	// The parts of the run. Only an answer for one run has them: lists and frames do not.
	Spans []VerifySpan `json:"spans,omitempty" contract:"maxItems=500"`
	// The median of the last passes of the same command, when it has 3 or more.
	UsualMs int64 `json:"usualMs,omitempty" contract:"minimum=0"`
	// The folder of the request, when the run ran on another machine.
	FromDir string `json:"fromDir,omitempty"`
}

// One part of a run that its output names: a package, a file or a suite. The daemon makes it from the lines of the
// log.
//
//contract:verify-run
type VerifySpan struct {
	Name       string     `json:"name"`
	State      string     `json:"state" contract:"enum=running|passed|cached|failed|skipped"` // SpanRunning, SpanPassed, SpanCached, SpanFailed or SpanSkipped
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	DurationMs int64      `json:"durationMs,omitempty" contract:"minimum=0"`
}

// The states of a VerifySpan.
const (
	SpanRunning = "running"
	SpanPassed  = "passed"
	SpanCached  = "cached"
	SpanFailed  = "failed"
	SpanSkipped = "skipped"
)

// The answer of GET /v1/verify/machines: this machine and each member of the group.
//
//contract:verify-run
type VerifyMachines struct {
	Machines []VerifyMachine `json:"machines"`
}

// One machine and its load. A machine that does not answer is offline and has no load.
//
//contract:verify-run
type VerifyMachine struct {
	Machine string      `json:"machine"`
	Online  bool        `json:"online"`
	Load    *VerifyLoad `json:"load,omitempty"`
}

// The body of POST /v1/verify/runs/{id}/again. It gives no command and no folder: the daemon takes them from its
// record.
//
//contract:verify-run
type VerifyAgain struct {
	Fresh bool `json:"fresh,omitempty"`
	Full  bool `json:"full,omitempty"`
}

// A running run with no output and no CPU time for a time. The machine that runs the command sets it, and removes
// it when output or CPU time comes again.
//
//contract:verify-run
type VerifyStall struct {
	// The last output or CPU time of the command.
	Since time.Time `json:"since"`
	// The text for the user.
	Hint string `json:"hint"`
	// macOS only: the screen of that machine was locked at the last check.
	ScreenLocked bool `json:"screenLocked,omitempty"`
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

// The body of POST /v1/verify, from the oversire verify command. env is for loopback only and is never stored.
//
//contract:verify-run
type VerifyRequest struct {
	Argv []string `json:"argv"`
	// An absolute path on the machine of the CLI.
	Dir     string            `json:"dir"`
	Env     map[string]string `json:"env,omitempty"`
	Full    bool              `json:"full,omitempty"`
	Fresh   bool              `json:"fresh,omitempty"`
	Session string            `json:"session,omitempty"`
	Harness string            `json:"harness,omitempty"`
	// The ticket of the session that asks, from the ticket ledger.
	Item string `json:"item,omitempty"`
}

// The answer to a request.
//
//contract:verify-run
type VerifyRunAnswer struct {
	Run    VerifyRun    `json:"run"`
	Answer VerifyAnswer `json:"answer"`
	// The id of this request in the waiter list.
	Waiter string `json:"waiter"`
}

// A page of runs, newest first.
//
//contract:verify-run
type VerifyRunsPage struct {
	Runs []VerifyRun `json:"runs"`
	Next string      `json:"next,omitempty"`
}

// The log of a run from a byte offset.
//
//contract:verify-run
type VerifyLog struct {
	Run string `json:"run"`
	// UTF-8 text of the log from the offset.
	Data string `json:"data"`
	// The byte offset to ask for next.
	Next int64 `json:"next" contract:"minimum=0"`
	Done bool  `json:"done"`
	// The parts that changed after the offset of the request. A read from 0 or from the end has all.
	Spans []VerifySpan `json:"spans,omitempty"`
}

// The load of one machine.
//
//contract:verify-run
type VerifyLoad struct {
	Machine    string `json:"machine"`
	Slots      int    `json:"slots" contract:"minimum=0"`
	Running    int    `json:"running" contract:"minimum=0"`
	Queued     int    `json:"queued" contract:"minimum=0"`
	TakeRemote bool   `json:"takeRemote"`
	// Why this machine takes no run of another machine now, when takeRemote is true. Absent: it takes them.
	Refuses    string            `json:"refuses,omitempty"`
	Toolchains []VerifyToolchain `json:"toolchains,omitempty"`
	// owner/name of the repos that have a slot checkout.
	Warm []string `json:"warm,omitempty"`
	// The managers that can install a pinned toolchain here: mise, go.
	Installs []string `json:"installs,omitempty"`
}

// The Verify settings of one machine (Settings > Machines).
//
//contract:verify-run
type VerifyMachineSettings struct {
	Slots int `json:"slots" contract:"minimum=1 maximum=32"`
	// Take runs from other machines.
	TakeRemote bool `json:"takeRemote"`
}

// Which runs go to other machines: heavy (default), all or none.
//
//contract:verify-run
type VerifyPlace string

const (
	VerifyPlaceHeavy VerifyPlace = "heavy"
	VerifyPlaceAll   VerifyPlace = "all"
	VerifyPlaceNone  VerifyPlace = "none"
)

// The Verify placement of the group, kept on the home daemon. order: the machines in the order that get runs
// first. An empty order keeps the old sort. place: which runs go to other machines.
//
//contract:verify-run
type VerifyPlacement struct {
	Order     []string    `json:"order" contract:"maxItems=64 uniqueItems items.minLength=1"`
	Place     VerifyPlace `json:"place"`
	UpdatedAt *time.Time  `json:"updatedAt,omitempty"`
	// The machine of the change.
	UpdatedBy string `json:"updatedBy,omitempty"`
}

// The request of a machine to the home ledger.
//
//contract:verify-run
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

// The answer of the home ledger to a claim.
//
//contract:verify-run
type VerifyClaimAnswer struct {
	State VerifyClaimState `json:"state"`
	Run   *VerifyRun       `json:"run,omitempty"`
	// The group placement. Home sets it only for state claimed. An old home sends none.
	Placement *VerifyPlacement `json:"placement,omitempty"`
}

// A requester sends it to the machine that runs the test.
//
//contract:verify-run
type VerifyRemote struct {
	// The claimed record.
	Run  VerifyRun `json:"run"`
	Argv []string  `json:"argv"`
	// Only the listed names.
	Env map[string]string `json:"env,omitempty"`
	// The commit on the hidden ref.
	Head string `json:"head"`
	// An upload of uncommitted files follows.
	Files bool `json:"files,omitempty"`
	// The folder of the main repo in the slot. Only for a run with linked repos.
	Path string `json:"path,omitempty"`
	// The linked repos. Link n (from 1) has its commit on refs/oversire/verify/<key>-<n>.
	Links []VerifyRemoteLink `json:"links,omitempty"`
	// The default branch of the repo. The target sets refs/heads/<base> and refs/remotes/origin/<base> of the
	// mirror to baseHead. With baseHead, or none of the two.
	// Go-only: BaseHead is its tip on refs/oversire/verify/<key>-base.
	Base string `json:"base,omitempty"`
	// The tip of the default branch, on refs/oversire/verify/<key>-base.
	BaseHead string `json:"baseHead,omitempty"`
	// The prepare command of the repo. The target runs it in the main checkout after the installs of the
	// lockfiles.
	// Go-only: Fresh runs it again.
	Prepare string `json:"prepare,omitempty"`
	// The request is fresh: the target runs the prepare command again.
	Fresh bool `json:"fresh,omitempty"`
}

// A linked repo of a run on another machine.
// Go-only: link n (from 1) has its commit on refs/oversire/verify/<key>-<n>.
//
//contract:verify-run
type VerifyRemoteLink struct {
	// owner/name from origin.
	Repo string `json:"repo"`
	// The folder of the linked repo in the slot.
	Path string `json:"path"`
	// The commit on the hidden ref of the link.
	Head string `json:"head"`
	// An upload of uncommitted files of the link follows.
	Files bool `json:"files,omitempty"`
	// The default branch of the linked repo. With baseHead, or none of the two.
	// Go-only: BaseHead is its tip on refs/oversire/verify/<key>-<n>-base.
	Base string `json:"base,omitempty"`
	// The tip of the default branch of the link, on refs/oversire/verify/<key>-<n>-base.
	BaseHead string `json:"baseHead,omitempty"`
}

// What the pre-push hook does when the tree has no full pass. A repo with no record is warn.
//
//contract:verify-run
type VerifyPushCheck string

const (
	PushCheckWarn  VerifyPushCheck = "warn"
	PushCheckBlock VerifyPushCheck = "block"
	PushCheckOff   VerifyPushCheck = "off"
)

// A CI job that the local commands cover. The daemon posts the commit status oversire/verify/<job>. The job * with
// a workflow is all jobs of the workflow, and the status is oversire/verify/<workflow>.
//
//contract:verify-run
type VerifyJobCover struct {
	Workflow string `json:"workflow,omitempty"`
	Job      string `json:"job"`
	// Each entry is [<path>:]<command line>, with path from the repo root. Each entry needs a passed full run on
	// the tree. An empty list: one passed full run of the repo on the tree covers the job.
	Commands []string `json:"commands"`
}

// Name is <job> in the commit status oversire/verify/<job>: the job, or the workflow for the job *.
func (j VerifyJobCover) Name() string {
	if j.Job == "*" {
		return j.Workflow
	}
	return j.Job
}

// The Verify settings of one repo (the settings card and the coverage).
// Go-only: a repo with no record has PushCheckWarn.
//
//contract:verify-run
type VerifyRepoSettings struct {
	Repo      string           `json:"repo"`
	PushCheck VerifyPushCheck  `json:"pushCheck"`
	Jobs      []VerifyJobCover `json:"jobs"`
	// The names of env vars in the key.
	Env []string `json:"env,omitempty"`
	// Extra linked repos of a run: owner/name of a repo one or two folders up, or a path such as ../name. Verify
	// adds them to the key and sends them to a member.
	Links []string `json:"links,omitempty"`
	// A machine.
	RunOn string `json:"runOn,omitempty"`
	// A shell command that a member runs in the main checkout after the lockfiles install. It runs again only when
	// the command or a lockfile changes, or on a fresh run.
	Prepare string `json:"prepare,omitempty"`
	// Tool pins for Verify, as tool@version with an exact version (2.14.0). The machine of the run installs each
	// one with mise and puts its bin folders first on the PATH. A pin of the same tool in the mise config of the
	// repo wins.
	Pins []string `json:"pins,omitempty" contract:"items.pattern=^[^@\\s]\\S*@[0-9]+\\.[0-9]+\\.[0-9]+$"`
	// Test scripts of the repo, as paths from the repo root. The Verify gate refuses them like a test command.
	Wrappers  []string   `json:"wrappers,omitempty" contract:"items.pattern=^[^/]"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
	// The systems on which a pass counts for all of them. Not set: only the platform of the machine that asks.
	OS []string `json:"os,omitempty" contract:"minItems=1 uniqueItems items.enum=mac|linux|windows items.type=string"`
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

// The answer to the pre-push hook.
//
//contract:verify-run
type VerifyPushCheckAnswer struct {
	Mode    VerifyPushCheck `json:"mode"`
	Covered bool            `json:"covered"`
	// The jobs with no pass.
	Missing []string `json:"missing,omitempty"`
	// The passes that cover.
	Runs []string `json:"runs,omitempty"`
}

// A record of a posted commit status.
//
//contract:verify-run
type VerifyStatus struct {
	Repo  string `json:"repo"`
	SHA   string `json:"sha"`
	Tree  string `json:"tree,omitempty"`
	Job   string `json:"job"`
	State string `json:"state" contract:"enum=success"` // success
	// The VerifyRun id.
	Run     string    `json:"run"`
	Machine string    `json:"machine,omitempty"`
	At      time.Time `json:"at"`
}

// The posted statuses.
//
//contract:verify-run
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

// The tests that a test map selected for a request.
//
//contract:verify-run
type VerifySelection struct {
	// off: no selection, the whole tree is the key. cached: all units passed before. some: only some units run.
	// all: all units run. full: --full or --fresh.
	Mode string `json:"mode" contract:"enum=off|cached|some|all|full"`
	// Why the mode is off, or what the selection did.
	Reason   string `json:"reason,omitempty"`
	Suite    string `json:"suite,omitempty"`
	Revision int    `json:"revision,omitempty" contract:"minimum=0"`
	// The command after the selection.
	Argv   []string    `json:"argv,omitempty"`
	RunKey string      `json:"runKey,omitempty" contract:"pattern=^[0-9a-f]{64}$"`
	Units  []UnitState `json:"units,omitempty"`
	// The number of unmapped files.
	Unmapped int `json:"unmapped,omitempty" contract:"minimum=0"`
}

// One test unit of a selection.
//
//contract:verify-run
type UnitState struct {
	Name string `json:"name"`
	Key  string `json:"key" contract:"pattern=^[0-9a-f]{64}$"`
	// run: in the command. cached: a pass of the same key. passed, failed: after the run. suspect: failed with an
	// earlier pass of its key.
	State       string     `json:"state" contract:"enum=run|cached|passed|failed|suspect"`
	PassAt      *time.Time `json:"passAt,omitempty"`
	PassMachine string     `json:"passMachine,omitempty"`
}

// The Verify stats of the Insights page. Contract: verify-stats.json.

// The request counts of one period.
//
//contract:verify-stats
type VerifyCounts struct {
	Requests int `json:"requests" contract:"minimum=0"`
	Ran      int `json:"ran" contract:"minimum=0"`
	Cached   int `json:"cached" contract:"minimum=0"`
	Shared   int `json:"shared" contract:"minimum=0"`
	// CI jobs that a local pass covered. Absent until the daemon posts statuses.
	CIJobsCovered *int `json:"ciJobsCovered,omitempty" contract:"minimum=0"`
	// The run time of the runs that a cached or shared answer did not run again.
	SavedSeconds float64 `json:"savedSeconds" contract:"minimum=0"`
}

// The slots of one machine.
//
//contract:verify-stats
type VerifySlots struct {
	Machine string  `json:"machine"`
	Used    float64 `json:"used" contract:"minimum=0"`
	Total   int     `json:"total" contract:"minimum=0"`
}

// The waits for a slot.
//
//contract:verify-stats
type VerifyWaits struct {
	MedianSeconds float64 `json:"medianSeconds" contract:"minimum=0"`
	P90Seconds    float64 `json:"p90Seconds" contract:"minimum=0"`
	Over5Min      int     `json:"over5min" contract:"minimum=0"`
	// The most requests in the queue at the same time.
	PeakQueue      int        `json:"peakQueue" contract:"minimum=0"`
	PeakAt         *time.Time `json:"peakAt,omitempty"`
	MemoryPressure string     `json:"memoryPressure,omitempty" contract:"enum=normal|warn|critical"`
}

// The requests of one repo.
//
//contract:verify-stats
type VerifyRepoStats struct {
	Repo       string  `json:"repo"`
	Requests   int     `json:"requests" contract:"minimum=0"`
	CachedRate float64 `json:"cachedRate" contract:"minimum=0 maximum=1"`
	// The median time of a run that ran.
	MedianSeconds float64 `json:"medianSeconds" contract:"minimum=0"`
	// Selected targets of the last run. Absent without a test map.
	Selected *int   `json:"selected,omitempty" contract:"minimum=0"`
	Targets  *int   `json:"targets,omitempty" contract:"minimum=0"`
	MapKind  string `json:"mapKind,omitempty"`
	MapState string `json:"mapState,omitempty"`
}

// The Verify stats of the last `days` days.
// Go-only: the body of GET /v1/verify/stats.
//
//contract:verify-stats
type VerifyStats struct {
	Days  int       `json:"days" contract:"enum=7|30"`
	Org   string    `json:"org,omitempty"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	VerifyCounts
	Previous VerifyCounts  `json:"previous"`
	Slots    []VerifySlots `json:"slots"`
	// Requests for each hour of the day, local time of the daemon. All organizations.
	ByHour []int             `json:"byHour" contract:"minItems=24 maxItems=24 items.minimum=0"`
	Waits  VerifyWaits       `json:"waits"`
	Repos  []VerifyRepoStats `json:"repos"`
	// Go-only: Bypass is nil when the daemon has no events table.
	Bypass *VerifyBypass `json:"bypass,omitempty"`
}

// VerifyBypassCounts are the test and build commands of the agents. Local includes Escapes.
type VerifyBypassCounts struct {
	Turns       int `json:"turns" contract:"minimum=0"`
	UnseenTurns int `json:"unseenTurns" contract:"minimum=0"`
	Verified    int `json:"verified" contract:"minimum=0"`
	Local       int `json:"local" contract:"minimum=0"`
	Escapes     int `json:"escapes" contract:"minimum=0"`
	Refused     int `json:"refused" contract:"minimum=0"`
	// Git commands that skip the git hooks.
	HookBypasses int `json:"hookBypasses,omitempty" contract:"minimum=0"`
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

// The counts of one agent (harness/model) or one repo. An empty name is no repo.
//
//contract:verify-stats
type VerifyBypassRow struct {
	Name string `json:"name"`
	VerifyBypassCounts
}

// The use of Verify by the agents in the period, from the turn.ended rows of the events table of the daemon.
// turns: turns with hook counts. unseenTurns: turns of Orca sessions that the hooks did not see. local includes
// escapes.
//
//contract:verify-stats
type VerifyBypass struct {
	VerifyBypassCounts
	Agents []VerifyBypassRow `json:"agents"`
	Repos  []VerifyBypassRow `json:"repos"`
}
