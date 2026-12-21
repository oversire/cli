package wire

import "time"

// A conductor run: many leaf tickets on one integration branch (contract/schema/conduct.json).
// The home daemon keeps the record (OVERSIRE-1152). The Run* names belong to runbook runs (runbook.go).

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

// ConductFinishMode is what gate 3 does after the full suites.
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

// ConductFinish is the end of a run: gate 3, then the merge to main or a stop.
type ConductFinish struct {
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
	Until    *time.Time         `json:"until,omitempty"`   // the wake time of a parked worker
	Note     string             `json:"note,omitempty"`
	Report   *ConductReport     `json:"report,omitempty"`
	Merge    *ConductMerge      `json:"merge,omitempty"`
	Tokens   *TokenCounts       `json:"tokens,omitempty"`
	Started  *time.Time         `json:"started,omitempty"`
	Reported *time.Time         `json:"reported,omitempty"`
	Merged   *time.Time         `json:"merged,omitempty"`
}

// ConductLogLine is one line of the log of a run. Kind is an event kind, or empty.
type ConductLogLine struct {
	At        time.Time `json:"at"`
	Kind      string    `json:"kind,omitempty"`
	Key       string    `json:"key,omitempty"`
	Text      string    `json:"text"`
	ActorType ActorType `json:"actorType"`
	Actor     string    `json:"actor,omitempty"` // the name of an agent; empty for a person
}

// ConductRun is the record of a run: the answer of the /v1/runs routes and the run of a conductRun frame.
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
	Gates        ConductGates      `json:"gates"`
	Conductor    ConductConductor  `json:"conductor"`
	State        ConductState      `json:"state"`
	Reason       string            `json:"reason,omitempty"` // why the run is paused, waiting or stopped
	Tickets      []ConductWorker   `json:"tickets"`          // in the order of the plan
	Finish       *ConductFinish    `json:"finish,omitempty"`
	Log          []ConductLogLine  `json:"log"` // oldest first
	Tokens       *TokenCounts      `json:"tokens,omitempty"`
	Started      time.Time         `json:"started"`
	Updated      time.Time         `json:"updated"`
	Ended        *time.Time        `json:"ended,omitempty"`
}

// MaxConductLog is the number of log lines that a run keeps: the newest.
const MaxConductLog = 500
