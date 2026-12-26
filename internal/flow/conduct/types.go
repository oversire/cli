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

// epic: the leaf tickets of an epic. parent: the children of a parent item. The parent itself has no worker.
//
//contract:conduct
type ConductScopeKind string

const (
	ConductEpic   ConductScopeKind = "epic"
	ConductParent ConductScopeKind = "parent"
)

// The epic or the parent item of a run.
//
//contract:conduct
type ConductScope struct {
	Kind ConductScopeKind `json:"kind"`
	// The key of the project, for example OVERSIRE.
	Project string `json:"project" contract:"maxLength=50 pattern=^[A-Z][A-Z0-9_]*$"`
	// The id of the epic in its tracker. Only with the kind epic.
	Epic string `json:"epic,omitempty" contract:"minLength=1"`
	// The short id of the epic, for example 4a44bd. Only with the kind epic.
	ShortID string `json:"shortId,omitempty" contract:"minLength=1 maxLength=60"`
	// The key of the parent, or the key of the epic on a tracker that has epic keys.
	Key string `json:"key,omitempty" contract:"ref=review.Key"`
	// The item of the event rows: the event key of the epic, or the key of the parent.
	Item string `json:"item" contract:"minLength=1 maxLength=60"`
	// The title of the epic or of the parent.
	Title string `json:"title"`
}

// subagent: a native subagent of the conductor, in the process of its harness. session: an oversire worker
// session, for another harness, account or machine.
//
//contract:conduct
type ConductWorkerKind string

const (
	ConductSubagent ConductWorkerKind = "subagent" // a native subagent of the conductor
	ConductSession  ConductWorkerKind = "session"  // an oversire worker session
)

// Gate 2, after a merge into the run branch. touched: only when the merge touches files that merged tickets touch.
// each: after each merge. off: gate 2 does not run.
//
//contract:conduct
type ConductMergeGate string

const (
	MergeGateTouched ConductMergeGate = "touched"
	MergeGateEach    ConductMergeGate = "each"
	MergeGateOff     ConductMergeGate = "off"
)

// Gate 3 always runs the full suites and the extra commands of the run. merge: then the daemon merges the run
// branch to main locally. stop: then the run waits for you.
//
//contract:conduct
type ConductFinishMode string

const (
	FinishMerge ConductFinishMode = "merge" // a local merge of the run branch to main
	FinishStop  ConductFinishMode = "stop"  // the run waits for the user
)

// The gate settings of a run. Gate 1 is the localized tests of the spec, and each worker runs it.
//
//contract:conduct
type ConductGates struct {
	Merge  ConductMergeGate  `json:"merge"`
	Finish ConductFinishMode `json:"finish"`
	// The extra commands of gate 3, as <repo>:<command line>, for example oversire:./build.sh --selftest.
	Extra []string `json:"extra" contract:"maxItems=10 items.maxLength=500 items.pattern=^[a-z0-9][a-z0-9._-]*:\\S.*$"`
}

// running: starts go when a slot and the pace allow. paused: no new start, and the running workers go on.
// finishing: gate 3 runs. waiting: the run needs you (gate 3 failed, or the run stops before the merge to main).
// done: merged to main. stopped: a person or the conductor ended the run.
//
//contract:conduct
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

// open: the ticket does not run. starting: the conductor starts it. working: it works. parked: it waits for the
// pace until `until`. reported: the worker reported, and the conductor merges. blocked: the report says blocked.
// merged: merged into the run branch. skipped: the ticket gets no worker. starting, working and parked hold a
// slot.
//
//contract:conduct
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

// The session that drives the run. It follows the playbook and does not edit code.
//
//contract:conduct
type ConductConductor struct {
	// The session id in the harness.
	Session string `json:"session,omitempty" contract:"minLength=1"`
	Harness string `json:"harness,omitempty" contract:"ref=Harness"`
	Model   string `json:"model,omitempty" contract:"minLength=1"`
	// The defined account id, <harness>:<id>.
	Account string `json:"account,omitempty" contract:"ref=store.AgentAccountDefID"`
}

// One test command of a report.
//
//contract:conduct
type ConductTest struct {
	Cmd    string `json:"cmd" contract:"minLength=1 maxLength=500"`
	Passed int    `json:"passed" contract:"minimum=0"`
	Failed int    `json:"failed" contract:"minimum=0"`
}

// A file of the work that the spec named differently.
//
//contract:conduct
type ConductDiffer struct {
	File string `json:"file" contract:"minLength=1 maxLength=500"`
	Why  string `json:"why" contract:"minLength=1 maxLength=300"`
}

// The JSON report of a worker (oversire worker done --report-file).
//
//contract:conduct
type ConductReport struct {
	// done: the work is complete. blocked: the worker cannot go on.
	Verdict string `json:"verdict" contract:"enum=done|blocked"`
	// The note of the report.
	Note string `json:"note,omitempty" contract:"maxLength=2000"`
	// Repo to the head commit of the worker branch.
	Commits map[string]string `json:"commits" contract:"ref=Shas"`
	// The test commands of gate 1.
	Tests   []ConductTest   `json:"tests" contract:"maxItems=50"`
	Differs []ConductDiffer `json:"differs" contract:"maxItems=50"`
	// The count of the UI shots in $RUN/shots/<key>.
	Shots int `json:"shots" contract:"minimum=0"`
	// What is open at the end, for example a manual check.
	Open []string `json:"open" contract:"maxItems=20 items.minLength=1 items.maxLength=300"`
}

// One command of a gate 2 or gate 3 run.
//
//contract:conduct
type ConductGateRun struct {
	Repo string `json:"repo" contract:"ref=Repo"`
	// The folder where the command ran.
	Dir string `json:"dir" contract:"ref=Path"`
	// The command and its arguments.
	Cmd []string `json:"cmd" contract:"minItems=1 maxItems=50 items.minLength=1"`
	// The id of the Verify run.
	Verify string `json:"verify,omitempty" contract:"minLength=1"`
	// passed, failed or cached: Verify answered a former pass.
	State  string `json:"state" contract:"enum=passed|failed|cached"`
	Passed int    `json:"passed" contract:"minimum=0"`
	Failed int    `json:"failed" contract:"minimum=0"`
}

// The result of gate 2 or gate 3 on the run branch.
//
//contract:conduct
type ConductGate struct {
	// 2 or 3.
	Gate int `json:"gate" contract:"enum=2|3"`
	// skipped: the gate did not run, for gate 2 with the mode off or touched.
	State string           `json:"state" contract:"enum=passed|failed|skipped"`
	Runs  []ConductGateRun `json:"runs" contract:"maxItems=100"`
	// Repo to the tree sha that the gate ran on.
	Trees map[string]string `json:"trees" contract:"ref=Shas"`
	At    time.Time         `json:"at"`
}

// The merge of a worker branch into the run branch.
//
//contract:conduct
type ConductMerge struct {
	// merged, conflict, or gateFailed: the merge stays and the run pauses until a fixed conduct merge passes.
	State string `json:"state" contract:"enum=merged|conflict|gateFailed"`
	// Repo to the merge commit.
	Commits map[string]string `json:"commits" contract:"ref=Shas"`
	// The files in conflict.
	Conflicts []string `json:"conflicts" contract:"maxItems=100 items.minLength=1 items.maxLength=500"`
	// Gate 2 after the merge, when it ran.
	Gate *ConductGate `json:"gate,omitempty"`
	At   time.Time    `json:"at"`
}

// The end of a run: gate 3, then the merge to main or a stop.
//
//contract:conduct
type ConductFinish struct {
	// True: the body only marks the start of the finish. The run goes to finishing, and the daemon saves no
	// finish.
	Begin bool `json:"begin,omitempty"`
	// Gate 3. Absent when it did not run.
	Gate *ConductGate `json:"gate,omitempty"`
	// Repo to the merge commit on main. Empty when the run does not merge.
	Main map[string]string `json:"main" contract:"ref=Shas"`
	// True when the run stopped before the merge to main: the mode stop, or a failed gate 3.
	Stopped bool `json:"stopped,omitempty"`
	// Why the run stopped.
	Note string    `json:"note,omitempty" contract:"maxLength=2000"`
	At   time.Time `json:"at"`
}

// One leaf ticket of a run. A worker runs only on a leaf ticket.
//
//contract:conduct
type ConductWorker struct {
	Key   string `json:"key" contract:"ref=review.Key"`
	Title string `json:"title"`
	// The key of the parent item in the tracker.
	Parent string `json:"parent,omitempty" contract:"ref=review.Key"`
	// The keys of the run that the ticket waits for.
	Blockers []string `json:"blockers" contract:"maxItems=50 items.ref=review.Key"`
	// The open blockers of the ticket outside the run.
	External []string `json:"external" contract:"maxItems=50 items.ref=review.Key"`
	// The repos that the spec of the ticket names. A spec that names no repo gets all the repos of the run.
	Repos []string           `json:"repos" contract:"maxItems=20 items.ref=Repo"`
	Kind  ConductWorkerKind  `json:"kind"`
	State ConductWorkerState `json:"state"`
	// The worker group: <root>/.wt/<key in lower case>.
	Group string `json:"group,omitempty" contract:"ref=Path"`
	// The branch of the worker: the key in lower case.
	Branch string `json:"branch,omitempty" contract:"pattern=^[a-z0-9][a-z0-9_-]*$"`
	// The session id of a session worker, in its harness.
	Session string `json:"session,omitempty" contract:"minLength=1"`
	// The id of the subagent in the harness of the conductor.
	Subagent string `json:"subagent,omitempty" contract:"minLength=1"`
	Harness  string `json:"harness,omitempty" contract:"ref=Harness"`
	Model    string `json:"model,omitempty" contract:"minLength=1"`
	// The defined account id, <harness>:<id>.
	Account string `json:"account,omitempty" contract:"ref=store.AgentAccountDefID"`
	// The machine of a session worker that runs on another machine of the group. Absent: the machine of the run.
	Machine string `json:"machine,omitempty" contract:"ref=daemon.MachineName"`
	// The workspace root on that machine. The worker group is <root>/.wt/<key in lower case>.
	Root string `json:"root,omitempty" contract:"ref=Path"`
	// The wake time of a parked worker.
	Until *time.Time `json:"until,omitempty"`
	// The note of the report, or why the ticket is blocked or skipped.
	Note string `json:"note,omitempty" contract:"maxLength=2000"`
	// The report of the worker.
	Report *ConductReport `json:"report,omitempty"`
	// The merge into the run branch.
	Merge *ConductMerge `json:"merge,omitempty"`
	// The tokens of the worker.
	Tokens   *usage.TokenCounts `json:"tokens,omitempty"`
	Started  *time.Time         `json:"started,omitempty"`
	Reported *time.Time         `json:"reported,omitempty"`
	Merged   *time.Time         `json:"merged,omitempty"`
}

// One line of the log of a run. The log keeps the newest 500 lines.
//
//contract:conduct
type ConductLogLine struct {
	At time.Time `json:"at"`
	// The event kind of the line, for example conduct.paused. Absent for a line with no row.
	Kind string `json:"kind,omitempty" contract:"pattern=^[a-z_]+(\\.[a-z_]+)+$"`
	// The ticket of the line, when it is about one ticket.
	Key       string          `json:"key,omitempty" contract:"ref=review.Key"`
	Text      string          `json:"text" contract:"minLength=1 maxLength=500"`
	ActorType event.ActorType `json:"actorType" contract:"ref=event.ActorType"`
	// The name of the agent. Absent for a person: the writer of the rows names the user.
	Actor string `json:"actor,omitempty" contract:"minLength=1 maxLength=200"`
}

// The record of a run: the answer of the /v1/runs routes. The daemon keeps one file for each run in
// <data>/conduct/<run>.json, so a run goes on after a restart.
//
//contract:conduct
type ConductRun struct {
	ID    string       `json:"id" contract:"ref=RunID"`
	Scope ConductScope `json:"scope"`
	// The machine of the conductor. Git runs there.
	Machine string `json:"machine" contract:"ref=daemon.MachineName"`
	// The workspace root. The run worktree is <root>/.wt/<branch>/<repo>.
	Root string `json:"root" contract:"ref=Path"`
	// The repos of the run. A worker group has a worktree for each repo of its ticket, and a link to the run
	// worktree for each other repo.
	Repos []string `json:"repos" contract:"minItems=1 maxItems=20 items.ref=Repo"`
	// The run branch, from main in each repo: epic-<short id> or <key in lower case>.
	Branch string `json:"branch" contract:"maxLength=80 pattern=^[a-z0-9][a-z0-9_-]*$"`
	// The folder of the run worktree group, <root>/.wt/<branch>.
	Worktree string `json:"worktree" contract:"ref=Path"`
	// Repo to the commit of main at the fork.
	Base map[string]string `json:"base" contract:"ref=Shas"`
	// $RUN in the prompts: the folder of the run files on the machine of the conductor,
	// <data>/conduct-files/<run>.
	Files string `json:"files" contract:"ref=Path"`
	// The most workers that run at the same time.
	Slots   int               `json:"slots" contract:"minimum=1 maximum=16"`
	Workers ConductWorkerKind `json:"workers"`
	// The OverSire agent name of a session worker.
	Agent string `json:"agent,omitempty" contract:"minLength=1"`
	// The defined account id of the workers, <harness>:<id>.
	AgentAccount string `json:"agentAccount,omitempty" contract:"ref=store.AgentAccountDefID"`
	// The other machines of the group where the run lets session workers start (conduct start --worker-machines).
	// The list is the grant: no command changes it after the start, and the grant ends when the run closes.
	WorkerMachines []string         `json:"workerMachines,omitempty" contract:"maxItems=10 items.ref=daemon.MachineName"`
	Gates          ConductGates     `json:"gates"`
	Conductor      ConductConductor `json:"conductor"`
	State          ConductState     `json:"state"`
	// Why the run is paused, waiting or stopped. User text.
	Reason string `json:"reason,omitempty" contract:"maxLength=2000"`
	// The leaf tickets of the run, in the order of the plan.
	Tickets []ConductWorker `json:"tickets" contract:"maxItems=500"`
	// The end of the run, when gate 3 ran.
	Finish *ConductFinish `json:"finish,omitempty"`
	// The log of the run, oldest first.
	Log []ConductLogLine `json:"log" contract:"maxItems=500"`
	// The tokens of the run: the conductor and all its workers.
	Tokens *usage.TokenCounts `json:"tokens,omitempty"`
	// When the run ends at the pace of its account. The routes fill it on the read; the daemon does not save it.
	Forecast *ConductForecast `json:"forecast,omitempty"`
	Started  time.Time        `json:"started"`
	Updated  time.Time        `json:"updated"`
	// When the run ended: done or stopped.
	Ended *time.Time `json:"ended,omitempty"`
}

// MaxConductLog is the number of log lines that a run keeps: the newest.
const MaxConductLog = 500

// The body of POST /v1/runs: the choices of a start and the scope as the CLI read it. tickets are the leaf tickets
// in plan order, in the state open. With dryRun the daemon answers a ConductPreview and saves nothing. With launch
// the daemon of machine starts the conductor session and answers a ConductLaunched; the conductor then runs the
// start itself. dryRun and launch do not go together.
//
//contract:conduct
type ConductStart struct {
	Scope ConductScope `json:"scope"`
	// The machine of the conductor. Git runs there.
	Machine string `json:"machine" contract:"ref=daemon.MachineName"`
	// The workspace root. The run worktree is <root>/.wt/<branch>/<repo>.
	Root string `json:"root" contract:"ref=Path"`
	// The repos of the run.
	Repos []string `json:"repos" contract:"minItems=1 maxItems=20 items.ref=Repo"`
	// The run branch. Absent: the daemon derives it from the scope.
	Branch string `json:"branch,omitempty" contract:"maxLength=80 pattern=^[a-z0-9][a-z0-9_-]*$"`
	// The folder of the run worktree group. Absent: the daemon derives it from the root and the branch.
	Worktree string `json:"worktree,omitempty" contract:"ref=Path"`
	// Repo to the commit of main at the fork.
	Base map[string]string `json:"base,omitempty" contract:"ref=Shas"`
	// $RUN in the prompts. Absent: the daemon uses <data>/conduct-files/<run>.
	Files string `json:"files,omitempty" contract:"ref=Path"`
	// The most workers that run at the same time, 1 to 8.
	Slots   int               `json:"slots" contract:"minimum=1 maximum=8"`
	Workers ConductWorkerKind `json:"workers"`
	// The OverSire agent name of a session worker.
	Agent string `json:"agent,omitempty" contract:"minLength=1"`
	// The defined account id of the workers, <harness>:<id>.
	AgentAccount string `json:"agentAccount,omitempty" contract:"ref=store.AgentAccountDefID"`
	// The other machines of the group where the run lets session workers start. Each name is a member of the
	// group, and not the machine of the run.
	WorkerMachines []string         `json:"workerMachines,omitempty" contract:"maxItems=10 items.ref=daemon.MachineName"`
	Gates          ConductGates     `json:"gates"`
	Conductor      ConductConductor `json:"conductor"`
	// The leaf tickets of the run, in the order of the plan.
	Tickets []ConductWorker `json:"tickets,omitempty" contract:"maxItems=500"`
	// True: the daemon answers the plan and makes nothing.
	DryRun bool `json:"dryRun,omitempty"`
	// True: an app asks the daemon of machine to start the conductor session. The daemon saves no run.
	Launch bool `json:"launch,omitempty"`
}

// The body of POST /v1/runs/{id}/next.
//
//contract:conduct
type ConductNextRequest struct {
	// The conductor session. It binds the run when the run has no conductor session, as after a launch.
	Session string `json:"session,omitempty" contract:"minLength=1"`
	// Ticket key to its open blockers outside the run, as the CLI read them last. A key that is absent keeps its
	// stored list.
	External map[string][]string `json:"external,omitempty" contract:"values.maxItems=50 values.items.ref=review.Key"`
}

// A ticket that starts. The daemon fills each field but prompt. The CLI makes the group and writes the prompt
// file, then the conductor spawns a worker with the file.
//
//contract:conduct
type ConductStartItem struct {
	Key   string `json:"key" contract:"ref=review.Key"`
	Title string `json:"title"`
	// The key of the parent item in the tracker.
	Parent string            `json:"parent,omitempty" contract:"ref=review.Key"`
	Kind   ConductWorkerKind `json:"kind"`
	// The repos that get a worktree: those of the ticket, else all the repos of the run.
	Repos []string `json:"repos" contract:"minItems=1 maxItems=20 items.ref=Repo"`
	// The worker group: <root>/.wt/<key in lower case>.
	Group string `json:"group" contract:"ref=Path"`
	// The branch of the worker: the key in lower case.
	Branch string `json:"branch" contract:"pattern=^[a-z0-9][a-z0-9_-]*$"`
	// The file of the prompt of the worker, an absolute path. The CLI fills it.
	Prompt string `json:"prompt,omitempty" contract:"ref=Path"`
	// Why the start failed and the ticket is open again. The CLI fills it; prompt is then absent.
	Note string `json:"note,omitempty" contract:"maxLength=2000"`
}

// A ready ticket that does not start. why is slots (all slots are in use), pace (the account is ahead of its pace,
// at its reserve, or its read failed) or paused (the run is paused). For pace, until and account come from the
// pace hold.
//
//contract:conduct
type ConductHeld struct {
	Key string `json:"key" contract:"ref=review.Key"`
	Why string `json:"why" contract:"enum=slots|pace|paused"`
	// When the starts of the account go again.
	Until *time.Time `json:"until,omitempty"`
	// The agent account that the pace holds.
	Account string `json:"account,omitempty" contract:"ref=agent-account.AgentAccountID"`
}

// When the run ends. There is no forecast before 3 merged tickets. Then it is the remaining tickets × the median
// ticket time ÷ the allowed slots. The median is that of merged − started for the merged tickets.
//
//contract:conduct
type ConductForecast struct {
	// The tickets that are not merged or skipped.
	Remaining int `json:"remaining" contract:"minimum=0"`
	// The median of merged − started for the merged tickets, in seconds.
	MedianSec int `json:"medianSec" contract:"minimum=0"`
	// The slots that the pace allows.
	Allowed int `json:"allowed" contract:"minimum=1"`
	// When the last ticket merges, at that pace.
	Done time.Time `json:"done"`
	// One line for the CLI and the app, for example: About 6 h 40 m: 20 tickets left, 1 h 20 m each, 4 slots.
	Text string `json:"text" contract:"minLength=1 maxLength=200"`
}

// The answer of POST /v1/runs with dryRun. run is the run that the start would make. problems lists what stops the
// start. lines are the text lines of conduct start --dry-run, so the CLI and the app show the same text.
//
//contract:conduct
type ConductPreview struct {
	Run ConductRun `json:"run"`
	// The slots that the pace allows now: slots, or the count of the running workers when the pace holds the
	// account.
	Allowed int `json:"allowed" contract:"minimum=0"`
	// The account of the next starts: that of the conductor, or that of the agent of the session workers.
	Account string `json:"account,omitempty" contract:"ref=store.AgentAccountDefID"`
	// Why the pace holds the account now. Absent when the starts can go.
	Hold *pace.PaceHold `json:"hold,omitempty"`
	// The names of the agent definitions of the daemon, for session workers. Empty for subagents.
	Agents []string `json:"agents" contract:"maxItems=200 items.minLength=1"`
	// What stops the start: an open run of the scope, a ticket in another open run, a blocker that is not a ticket
	// of the run. Empty: the start can go.
	Problems []string `json:"problems" contract:"maxItems=50 items.minLength=1 items.maxLength=500"`
	// The text lines of the plan: run, scope, branch, workers, gates, pace, forecast, problems.
	Lines []string `json:"lines" contract:"maxItems=60 items.minLength=1"`
}

// The answer of POST /v1/runs with launch: the daemon started the conductor session on its machine. The run record
// appears when the conductor runs the start.
//
//contract:conduct
type ConductLaunched struct {
	Scope ConductScope `json:"scope"`
	// The machine of the conductor session.
	Machine string `json:"machine" contract:"ref=daemon.MachineName"`
	// The session id of the conductor, in the book of the daemon.
	Session string `json:"session,omitempty" contract:"minLength=1"`
	// The start key of the conductor session: conduct:<run id>.
	Key string `json:"key" contract:"pattern=^conduct:r-[a-z0-9-]{1,60}$"`
}

// The answer of POST /v1/runs/{id}/next. start: the tickets that start now; the conductor makes the group and the
// prompt of each, then spawns a worker. starting: the claimed tickets that have no worker yet; do not spawn them
// again. held: the ready tickets that do not start. running counts the tickets that hold a slot, after the starts.
// allowed is slots when the pace lets the account start, else the count of the running workers. waits counts the
// open tickets that wait for a blocker. done is true when each ticket is merged or skipped. paused and stopped
// tell the state of the run.
//
//contract:conduct
type ConductNext struct {
	Run      string             `json:"run" contract:"ref=RunID"`
	Start    []ConductStartItem `json:"start" contract:"maxItems=8"`
	Starting []string           `json:"starting" contract:"maxItems=500 items.ref=review.Key"`
	Held     []ConductHeld      `json:"held" contract:"maxItems=500"`
	Running  int                `json:"running" contract:"minimum=0"`
	Slots    int                `json:"slots" contract:"minimum=1"`
	Allowed  int                `json:"allowed" contract:"minimum=0"`
	Waits    int                `json:"waits" contract:"minimum=0"`
	Done     bool               `json:"done"`
	Paused   bool               `json:"paused"`
	Stopped  bool               `json:"stopped"`
	Forecast *ConductForecast   `json:"forecast,omitempty"`
}

// The body of PATCH /v1/runs/{id}/workers/{key}. It binds a session or a subagent, sets the kind, the harness, the
// model, the account, the machine and the root, and moves the state: starting to working, working to parked,
// parked to working, or starting to open (a release after a failed group). An absent field keeps its value.
//
//contract:conduct
type ConductWorkerPatch struct {
	State ConductWorkerState `json:"state,omitempty"`
	Kind  ConductWorkerKind  `json:"kind,omitempty"`
	// The session id of a session worker, in its harness.
	Session string `json:"session,omitempty" contract:"minLength=1"`
	// The id of the subagent in the harness of the conductor.
	Subagent string `json:"subagent,omitempty" contract:"minLength=1"`
	Harness  string `json:"harness,omitempty" contract:"ref=Harness"`
	Model    string `json:"model,omitempty" contract:"minLength=1"`
	// The defined account id, <harness>:<id>.
	Account string `json:"account,omitempty" contract:"ref=store.AgentAccountDefID"`
	// The machine of a session worker on another machine of the group. It must be in workerMachines of the run.
	Machine string `json:"machine,omitempty" contract:"ref=daemon.MachineName"`
	// The workspace root on that machine. Absent: the root of the run.
	Root string `json:"root,omitempty" contract:"ref=Path"`
	// The wake time of a parked worker.
	Until *time.Time `json:"until,omitempty"`
	// The note of the worker, for example why the group failed.
	Note string `json:"note,omitempty" contract:"maxLength=2000"`
}
