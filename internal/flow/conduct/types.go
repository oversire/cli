// Package conduct is the conductor: a run of many leaf tickets on one integration branch
// (contract/schema/conduct.json). The home daemon keeps the record of each run (OVERSIRE-1152). The git steps of a
// run are in Kit, and the parts that go between the daemons of the group are in Remote.
package conduct

import (
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/usage"
)

// The event kinds of a run. Contract: event-kinds.json.
const (
	KindConductStarted        = "conduct.started"
	KindConductWorkerStarted  = "conduct.worker_started"
	KindConductWorkerReported = "conduct.worker_reported"
	KindConductMerged         = "conduct.merged"
	KindConductPaused         = "conduct.paused"
	KindConductResumed        = "conduct.resumed"
	KindConductFinished       = "conduct.finished"
)

// ConductScopeKind says what a run covers: the leaf tickets of an epic, or the children of a parent.
type ConductScopeKind string

const (
	ConductEpic   ConductScopeKind = "epic"
	ConductParent ConductScopeKind = "parent"
)

// ConductScope is the epic or the parent item of a run.
type ConductScope struct {
	Kind    ConductScopeKind `json:"kind"`
	Project string           `json:"project"`
	Epic    string           `json:"epic,omitempty"`    // the id of the epic in its tracker
	ShortID string           `json:"shortId,omitempty"` // the short id of the epic, for example 4a44bd
	Key     string           `json:"key,omitempty"`     // the key of the parent, or of an epic on a tracker with epic keys
	Item    string           `json:"item"`              // the item of the event rows: the event key of the epic, or the parent key
	Title   string           `json:"title"`
}

// ConductWorkerKind says what a worker is.
type ConductWorkerKind string

const (
	ConductSubagent ConductWorkerKind = "subagent" // a native subagent of the conductor
	ConductSession  ConductWorkerKind = "session"  // an oversire worker session
)

// ConductMergeGate is gate 2, after a merge into the run branch.
type ConductMergeGate string

const (
	MergeGateTouched ConductMergeGate = "touched"
	MergeGateEach    ConductMergeGate = "each"
	MergeGateOff     ConductMergeGate = "off"
)

// ConductFinishMode is what gate 3 does after its suites passed.
type ConductFinishMode string

const (
	FinishMerge ConductFinishMode = "merge" // a local merge of the run branch to main
	FinishStop  ConductFinishMode = "stop"  // the run waits for the user
)

// ConductGates are the gate settings of a run. Gate 1 is the localized tests of the spec; each worker runs it.
type ConductGates struct {
	Merge  ConductMergeGate  `json:"merge"`
	Finish ConductFinishMode `json:"finish"`
	Extra  []string          `json:"extra"` // the extra commands of gate 3, as <repo>:<command line>
}

// ConductState is the state of a run. Open set: a reader keeps a value that it does not know.
type ConductState string

const (
	ConductRunning   ConductState = "running"
	ConductPaused    ConductState = "paused"
	ConductFinishing ConductState = "finishing"
	ConductWaiting   ConductState = "waiting"
	ConductDone      ConductState = "done"
	ConductStopped   ConductState = "stopped"
)

// Open tells if the run can still go on.
func (s ConductState) Open() bool {
	return s == ConductRunning || s == ConductPaused || s == ConductFinishing || s == ConductWaiting
}

// ConductWorkerState is the state of a worker. Open set.
type ConductWorkerState string

const (
	WorkerOpen     ConductWorkerState = "open"
	WorkerStarting ConductWorkerState = "starting"
	WorkerWorking  ConductWorkerState = "working"
	WorkerParked   ConductWorkerState = "parked"
	WorkerReported ConductWorkerState = "reported"
	WorkerBlocked  ConductWorkerState = "blocked"
	WorkerMerged   ConductWorkerState = "merged"
	WorkerSkipped  ConductWorkerState = "skipped"
)

// Slot tells if the worker holds a slot of the run.
func (s ConductWorkerState) Slot() bool {
	return s == WorkerStarting || s == WorkerWorking || s == WorkerParked
}

// ConductConductor is the session that drives the run.
type ConductConductor struct {
	Session string `json:"session,omitempty"`
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
	Account string `json:"account,omitempty"` // the defined account id, <harness>:<id>
}

// ConductTest is one test command of a report.
type ConductTest struct {
	Cmd    string `json:"cmd"`
	Passed int    `json:"passed"`
	Failed int    `json:"failed"`
}

// ConductDiffer is a file of the work that the spec named differently.
type ConductDiffer struct {
	File string `json:"file"`
	Why  string `json:"why"`
}

// ConductReport is the JSON report of a worker.
type ConductReport struct {
	Verdict string            `json:"verdict"` // done or blocked
	Note    string            `json:"note,omitempty"`
	Commits map[string]string `json:"commits"` // repo to the head commit of the worker branch
	Tests   []ConductTest     `json:"tests"`   // the test commands of gate 1
	Differs []ConductDiffer   `json:"differs"`
	Shots   int               `json:"shots"` // the count of the UI shots in $RUN/shots/<key>
	Open    []string          `json:"open"`  // what is open at the end, for example a manual check
}

// ConductGateRun is one command of a gate 2 or gate 3 run.
type ConductGateRun struct {
	Repo   string   `json:"repo"`
	Dir    string   `json:"dir"`
	Cmd    []string `json:"cmd"`
	Verify string   `json:"verify,omitempty"` // the id of the Verify run
	State  string   `json:"state"`            // passed, failed or cached
	Passed int      `json:"passed"`
	Failed int      `json:"failed"`
}

// ConductGate is the result of gate 2 or gate 3 on the run branch.
type ConductGate struct {
	Gate  int               `json:"gate"`  // 2 or 3
	State string            `json:"state"` // passed, failed or skipped
	Runs  []ConductGateRun  `json:"runs"`
	Trees map[string]string `json:"trees"` // repo to the tree sha that the gate ran on
	At    time.Time         `json:"at"`
}

// ConductMerge is the merge of a worker branch into the run branch.
type ConductMerge struct {
	State     string            `json:"state"`          // merged, conflict or gateFailed
	Commits   map[string]string `json:"commits"`        // repo to the merge commit
	Conflicts []string          `json:"conflicts"`      // the files in conflict
	Gate      *ConductGate      `json:"gate,omitempty"` // gate 2 after the merge, when it ran
	At        time.Time         `json:"at"`
}

// ConductFinish is the end of a run: gate 3, then the merge to main or a stop. Begin only marks the start of
// the finish: the run goes to finishing, and the daemon saves no finish.
type ConductFinish struct {
	Begin   bool              `json:"begin,omitempty"`
	Gate    *ConductGate      `json:"gate,omitempty"` // gate 3
	Main    map[string]string `json:"main"`           // repo to the merge commit on main
	Stopped bool              `json:"stopped,omitempty"`
	Note    string            `json:"note,omitempty"`
	At      time.Time         `json:"at"`
}

// ConductWorker is one leaf ticket of a run. A worker runs only on a leaf ticket.
type ConductWorker struct {
	Key      string             `json:"key"`
	Title    string             `json:"title"`
	Parent   string             `json:"parent,omitempty"` // the key of the parent item in the tracker
	Blockers []string           `json:"blockers"`         // the keys of the run that the ticket waits for
	External []string           `json:"external"`         // the open blockers of the ticket outside the run
	Repos    []string           `json:"repos"`            // the repos that the spec names; none: all the repos of the run
	Kind     ConductWorkerKind  `json:"kind"`
	State    ConductWorkerState `json:"state"`
	Group    string             `json:"group,omitempty"`    // the worker group, <root>/.wt/<key in lower case>
	Branch   string             `json:"branch,omitempty"`   // the key in lower case
	Session  string             `json:"session,omitempty"`  // the session id of a session worker, in its harness
	Subagent string             `json:"subagent,omitempty"` // the id of the subagent in the harness of the conductor
	Harness  string             `json:"harness,omitempty"`
	Model    string             `json:"model,omitempty"`
	Account  string             `json:"account,omitempty"` // the defined account id, <harness>:<id>
	Machine  string             `json:"machine,omitempty"` // a session worker on another machine of the group; empty: the machine of the run
	Root     string             `json:"root,omitempty"`    // the workspace root on that machine
	Until    *time.Time         `json:"until,omitempty"`   // the wake time of a parked worker
	Note     string             `json:"note,omitempty"`
	Report   *ConductReport     `json:"report,omitempty"`
	Merge    *ConductMerge      `json:"merge,omitempty"`
	Tokens   *usage.TokenCounts `json:"tokens,omitempty"`
	Started  *time.Time         `json:"started,omitempty"`
	Reported *time.Time         `json:"reported,omitempty"`
	Merged   *time.Time         `json:"merged,omitempty"`
}

// ConductLogLine is one line of the log of a run. Kind is an event kind, or empty.
type ConductLogLine struct {
	At        time.Time       `json:"at"`
	Kind      string          `json:"kind,omitempty"`
	Key       string          `json:"key,omitempty"`
	Text      string          `json:"text"`
	ActorType event.ActorType `json:"actorType"`
	Actor     string          `json:"actor,omitempty"` // the name of an agent; empty for a person
}

// ConductRun is the record of a run: the answer of the /v1/runs routes.
type ConductRun struct {
	ID           string            `json:"id"`
	Scope        ConductScope      `json:"scope"`
	Machine      string            `json:"machine"` // the machine of the conductor; git runs there
	Root         string            `json:"root"`    // the workspace root; the run worktree is <root>/.wt/<branch>/<repo>
	Repos        []string          `json:"repos"`
	Branch       string            `json:"branch"`
	Worktree     string            `json:"worktree"`
	Base         map[string]string `json:"base"`  // repo to the commit of main at the fork
	Files        string            `json:"files"` // $RUN in the prompts: <data>/conduct-files/<run>
	Slots        int               `json:"slots"`
	Workers      ConductWorkerKind `json:"workers"`
	Agent        string            `json:"agent,omitempty"`        // the OverSire agent name of a session worker
	AgentAccount string            `json:"agentAccount,omitempty"` // the defined account id of the workers
	// WorkerMachines are the other machines of the group where the run lets session workers start. The list is the grant.
	WorkerMachines []string           `json:"workerMachines,omitempty"`
	Gates          ConductGates       `json:"gates"`
	Conductor      ConductConductor   `json:"conductor"`
	State          ConductState       `json:"state"`
	Reason         string             `json:"reason,omitempty"` // why the run is paused, waiting or stopped
	Tickets        []ConductWorker    `json:"tickets"`          // in the order of the plan
	Finish         *ConductFinish     `json:"finish,omitempty"`
	Log            []ConductLogLine   `json:"log"` // oldest first
	Tokens         *usage.TokenCounts `json:"tokens,omitempty"`
	Forecast       *ConductForecast   `json:"forecast,omitempty"` // filled on the read; not saved
	Started        time.Time          `json:"started"`
	Updated        time.Time          `json:"updated"`
	Ended          *time.Time         `json:"ended,omitempty"`
}

// MaxConductLog is the number of log lines that a run keeps: the newest.
const MaxConductLog = 500

// ConductStart is the body of POST /v1/runs: the choices of a start and the scope as the CLI read it.
// Tickets are the leaf tickets in plan order, in the state open. With DryRun the daemon answers a ConductPreview
// and saves nothing. With Launch the daemon of Machine starts the conductor session and answers a ConductLaunched;
// the conductor then runs the start itself. DryRun and Launch do not go together.
type ConductStart struct {
	Scope        ConductScope      `json:"scope"`
	Machine      string            `json:"machine"`
	Root         string            `json:"root"`
	Repos        []string          `json:"repos"`
	Branch       string            `json:"branch,omitempty"`   // empty: the run branch of the scope
	Worktree     string            `json:"worktree,omitempty"` // empty: <root>/.wt/<branch>
	Base         map[string]string `json:"base,omitempty"`
	Files        string            `json:"files,omitempty"` // empty: <data>/conduct-files/<run>
	Slots        int               `json:"slots"`
	Workers      ConductWorkerKind `json:"workers"`
	Agent        string            `json:"agent,omitempty"`
	AgentAccount string            `json:"agentAccount,omitempty"`
	// WorkerMachines are the other machines of the group where the run lets session workers start.
	WorkerMachines []string         `json:"workerMachines,omitempty"`
	Gates          ConductGates     `json:"gates"`
	Conductor      ConductConductor `json:"conductor"`
	Tickets        []ConductWorker  `json:"tickets,omitempty"`
	DryRun         bool             `json:"dryRun,omitempty"`
	Launch         bool             `json:"launch,omitempty"`
}

// ConductNextRequest is the body of POST /v1/runs/{id}/next. Session binds the run when it has no conductor
// session yet, as after a launch. External is the key of a ticket to its open blockers outside the run, as the CLI
// read them last; a missing map keeps the stored lists.
type ConductNextRequest struct {
	Session  string              `json:"session,omitempty"`
	External map[string][]string `json:"external,omitempty"`
}

// ConductStartItem is a ticket that starts. The daemon fills all but Prompt; the CLI fills it (an absolute path).
type ConductStartItem struct {
	Key    string            `json:"key"`
	Title  string            `json:"title"`
	Parent string            `json:"parent,omitempty"`
	Kind   ConductWorkerKind `json:"kind"`
	Repos  []string          `json:"repos"`
	Group  string            `json:"group"`
	Branch string            `json:"branch"`
	Prompt string            `json:"prompt,omitempty"`
	Note   string            `json:"note,omitempty"` // why the start failed; then the ticket is open again
}

// ConductHeld is a ready ticket that does not start. Why is slots, pace or paused. For pace, Until and Account
// come from PaceHold.
type ConductHeld struct {
	Key     string     `json:"key"`
	Why     string     `json:"why"`
	Until   *time.Time `json:"until,omitempty"`
	Account string     `json:"account,omitempty"`
}

// ConductForecast is when the run ends at the pace of the account of its workers.
type ConductForecast struct {
	Remaining int       `json:"remaining"` // the tickets that are not merged or skipped
	MedianSec int       `json:"medianSec"` // the median of Merged − Started of the merged tickets
	Allowed   int       `json:"allowed"`
	Done      time.Time `json:"done"`
	Text      string    `json:"text"` // the line of the CLI and the app
}

// ConductPreview is the answer of a dry run. Run is the run that the start would make. Agents are the names of
// the agent definitions of the daemon for session workers; empty for subagents. Problems lists what stops the
// start. Lines are the text lines of conduct start --dry-run, so the CLI and the app show the same text.
type ConductPreview struct {
	Run      ConductRun     `json:"run"`
	Allowed  int            `json:"allowed"`
	Account  string         `json:"account,omitempty"`
	Hold     *pace.PaceHold `json:"hold,omitempty"`
	Agents   []string       `json:"agents"`
	Problems []string       `json:"problems"`
	Lines    []string       `json:"lines"`
}

// ConductLaunched is the answer of a launch: the daemon started the conductor session on its machine.
// Key is conduct:<run id>.
type ConductLaunched struct {
	Scope   ConductScope `json:"scope"`
	Machine string       `json:"machine"`
	Session string       `json:"session,omitempty"`
	Key     string       `json:"key"`
}

// ConductNext is the answer of POST /v1/runs/{id}/next. Start are the tickets that start now. Starting are the
// claimed tickets with no bound worker yet: do not spawn them again. Allowed is Slots when the pace lets the
// account start, else the count of the running workers. Waits counts the tickets that wait on a blocker.
// Done is true when each ticket is merged or skipped.
type ConductNext struct {
	Run      string             `json:"run"`
	Start    []ConductStartItem `json:"start"`
	Starting []string           `json:"starting"`
	Held     []ConductHeld      `json:"held"`
	Running  int                `json:"running"`
	Slots    int                `json:"slots"`
	Allowed  int                `json:"allowed"`
	Waits    int                `json:"waits"`
	Done     bool               `json:"done"`
	Paused   bool               `json:"paused"`
	Stopped  bool               `json:"stopped"`
	Forecast *ConductForecast   `json:"forecast,omitempty"`
}

// ConductWorkerPatch is the body of PATCH /v1/runs/{id}/workers/{key}: it binds a session or a subagent, sets
// the kind, the harness, the model, the account, the machine and the root, and moves the state. An empty value
// keeps the field.
type ConductWorkerPatch struct {
	State    ConductWorkerState `json:"state,omitempty"`
	Kind     ConductWorkerKind  `json:"kind,omitempty"`
	Session  string             `json:"session,omitempty"`
	Subagent string             `json:"subagent,omitempty"`
	Harness  string             `json:"harness,omitempty"`
	Model    string             `json:"model,omitempty"`
	Account  string             `json:"account,omitempty"`
	Machine  string             `json:"machine,omitempty"` // must be in WorkerMachines of the run
	Root     string             `json:"root,omitempty"`
	Until    *time.Time         `json:"until,omitempty"`
	Note     string             `json:"note,omitempty"`
}
