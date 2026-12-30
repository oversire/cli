package checks

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// The CI documents and the answers of GET /v1/ci. Contract: ci.json.

//contract:refs
type RunRef struct {
	Account vendors.AccountID `json:"account"`
	Repo    *vendors.RepoRef  `json:"repo,omitempty"`
	ID      string            `json:"id"`
	Attempt int               `json:"attempt" contract:"minimum=1"`
}

func RunSubject(r RunRef) event.SubjectRef {
	b, _ := json.Marshal(r)
	return event.SubjectRef{Kind: "run", Ref: b}
}

//contract:refs
type JobRef struct {
	Run RunRef `json:"run"`
	ID  string `json:"id"`
}

//contract:ci
type CICheckKind string

const (
	CICheckRun    CICheckKind = "checkRun"
	CICheckStatus CICheckKind = "status"
)

//contract:ci
type CICheckState string

const (
	CICheckPending   CICheckState = "pending"
	CICheckRunning   CICheckState = "running"
	CICheckSuccess   CICheckState = "success"
	CICheckFailure   CICheckState = "failure"
	CICheckCancelled CICheckState = "cancelled"
	CICheckNeutral   CICheckState = "neutral"
	CICheckSkipped   CICheckState = "skipped"
)

// How the app gets the CI data: webhook (live events from the cloud) or poll.
//
//contract:ci
type CISource string

const (
	CISourceWebhook CISource = "webhook"
	CISourcePoll    CISource = "poll"
)

//contract:ci
type CIRollupState string

const (
	CIPending   CIRollupState = "pending"
	CIRunning   CIRollupState = "running"
	CISuccess   CIRollupState = "success"
	CIFailure   CIRollupState = "failure"
	CICancelled CIRollupState = "cancelled"
	CINone      CIRollupState = "none"
)

// One run, as the Swift Run. The app decodes `id` from a string or a number and writes a string. Times are ISO
// 8601 text. The app may write more fields later.
//
//contract:ci open
type CIRun struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	DisplayTitle string `json:"displayTitle"`
	Status       string `json:"status" contract:"ref=CIRunStatus"`
	Conclusion   string `json:"conclusion,omitempty"`
	HeadBranch   string `json:"headBranch"`
	HeadSha      string `json:"headSha"`
	Event        string `json:"event"`
	URL          string `json:"url"`
	UpdatedAt    string `json:"updatedAt"`
	CreatedAt    string `json:"createdAt"`
	StartedAt    string `json:"startedAt,omitempty"`
	Number       int    `json:"number"`
	WorkflowName string `json:"workflowName,omitempty"`
	ActorLogin   string `json:"actorLogin,omitempty"`
	Attempt      int    `json:"attempt,omitempty"`
	// The id of the git tree of the head commit. Two runs on one tree id run the same files.
	HeadTreeID string `json:"headTreeId,omitempty"`
	// The workflow file, for example .github/workflows/release.yml.
	WorkflowPath string `json:"workflowPath,omitempty"`
	WorkflowID   string `json:"workflowId,omitempty"`
}

// Linked gives what the link rules read of the run.
func (r CIRun) Linked() code.LinkedRun {
	return code.LinkedRun{Branch: r.HeadBranch, HeadSHA: r.HeadSha, Title: r.DisplayTitle}
}

// The body of a `checks.runs` doc. At most RUNS_PER_REPO runs for each repo. The default is 10.
// The setting runsPerRepo allows 1 to 100.
//
//contract:ci
type CIRunsDoc struct {
	Runs []CIRun `json:"runs"`
}

// The fields of a ChangeRequest in a `code.prs` doc that the daemon reads to resolve #123. The doc has more fields.
//
//contract:ci open
type CIPullRef struct {
	Number      int    `json:"number"`
	HeadRefName string `json:"headRefName"`
	HeadSha     string `json:"headSha,omitempty"`
	URL         string `json:"url"`
}

// The body of a `code.prs` doc, as the daemon reads it. It has no fixture folder: a fixture with only these
// fields does not decode as Swift MirrorPRs.
//
//contract:ci open
type CIPRsDoc struct {
	PRs []CIPullRef `json:"prs"`
}

// Same as Swift Step.
//
//contract:ci
type CIStep struct {
	Name        string `json:"name"`
	Status      string `json:"status,omitempty"`
	Conclusion  string `json:"conclusion,omitempty"`
	StartedAt   string `json:"startedAt,omitempty"`
	CompletedAt string `json:"completedAt,omitempty"`
}

// Same as Swift Job. The app may write more fields later.
//
//contract:ci open
type CIJob struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Status      string   `json:"status,omitempty"`
	Conclusion  string   `json:"conclusion,omitempty"`
	URL         string   `json:"url,omitempty"`
	StartedAt   string   `json:"startedAt,omitempty"`
	CompletedAt string   `json:"completedAt,omitempty"`
	RunnerName  string   `json:"runnerName,omitempty"`
	Steps       []CIStep `json:"steps,omitempty"`
	// The attempt of the run that this job belongs to.
	Attempt int `json:"attempt,omitempty"`
	// When the job entered the queue.
	CreatedAt string `json:"createdAt,omitempty"`
	// The runner labels that the job asked for.
	Labels []string `json:"labels,omitempty"`
}

// Why a job failed: the failed step, the annotations and the tail of the log.
//
//contract:ci
type CIFailureView struct {
	Job   string `json:"job"`
	JobID string `json:"jobId"`
	Step  string `json:"step,omitempty"`
	// The annotation texts.
	Messages []string `json:"messages"`
	// At most 40 lines. The app strips the time stamps of GitHub Actions with CILog.clean. The lines of other
	// vendors pass through.
	LogTail []string `json:"logTail,omitempty" contract:"maxItems=40"`
	URL     string   `json:"url,omitempty"`
}

// The body of a `checks.jobs` doc. The id is <owner>/<repo>/<run>/<attempt>.
//
//contract:ci
type CIJobsDoc struct {
	Repo       string          `json:"repo"`
	Run        string          `json:"run"`
	Attempt    int             `json:"attempt" contract:"minimum=1"`
	Status     string          `json:"status" contract:"ref=CIRunStatus"`
	Conclusion string          `json:"conclusion,omitempty"`
	Workflow   string          `json:"workflow,omitempty"`
	HeadSha    string          `json:"headSha"`
	HeadBranch string          `json:"headBranch"`
	Event      string          `json:"event"`
	URL        string          `json:"url"`
	Jobs       []CIJob         `json:"jobs"`
	Failures   []CIFailureView `json:"failures"`
	// True when the attempt is completed and the jobs, the failures and the log tails are complete. The app does
	// not fetch a final attempt again.
	Final     bool      `json:"final"`
	FetchedAt time.Time `json:"fetchedAt"`
}

// One run of a CIHistoryDoc and its jobs. The jobs of all attempts, each with `attempt`. An open run has the jobs
// that exist now.
//
//contract:ci
type CIHistoryEntry struct {
	Run  CIRun   `json:"run"`
	Jobs []CIJob `json:"jobs"`
}

// The body of a `checks.history` doc: the runs of one repo that were created on one UTC day. The id is
// <owner>/<repo>/<yyyy-mm-dd>. A day that is too large for one doc drops the steps of the passed jobs, then splits
// into the ids <owner>/<repo>/<yyyy-mm-dd>/<n> (n from 1). The daemon keeps 35 days.
//
//contract:ci
type CIHistoryDoc struct {
	Repo string `json:"repo"`
	Day  string `json:"day" contract:"pattern=^[0-9]{4}-[0-9]{2}-[0-9]{2}$"`
	// True when no run of the day is open and the day is older than 1 day.
	Final bool             `json:"final"`
	Runs  []CIHistoryEntry `json:"runs"`
}

// A check that is not Actions: a check run of another app, or a commit status (for example Vercel). It is read
// only.
//
//contract:ci
type CICheck struct {
	Name        string       `json:"name"`
	App         string       `json:"app,omitempty"`
	Kind        CICheckKind  `json:"kind"`
	State       CICheckState `json:"state"`
	Conclusion  string       `json:"conclusion,omitempty"`
	URL         string       `json:"url,omitempty"`
	StartedAt   string       `json:"startedAt,omitempty"`
	CompletedAt string       `json:"completedAt,omitempty"`
}

// The body of a `checks.commits` doc. The id is <owner>/<repo>/<sha>.
//
//contract:ci
type CIChecksDoc struct {
	Repo   string    `json:"repo"`
	Sha    string    `json:"sha"`
	PRs    []int     `json:"prs"`
	Checks []CICheck `json:"checks"`
	// True when each check is completed.
	Final     bool      `json:"final"`
	FetchedAt time.Time `json:"fetchedAt"`
}

type CIBudget = vendors.Budget

// The CI state of one tracked repo.
//
//contract:ci
type CIRepoState struct {
	Repo string `json:"repo"`
	// The display name of the CI provider, for example GitHub Actions. The daemon uses it in the 422 text "<CI>
	// has no X.".
	CI string `json:"ci"`
	// The raw values of Capability, for example logs, rerun, rerunJob, cancel, annotations.
	Capabilities []string `json:"capabilities"`
	// The time of the last good runs fetch of the repo.
	PolledAt *time.Time `json:"polledAt,omitempty"`
}

// Has tells if the CI provider of the repo has the capability c.
func (s CIRepoState) Has(c string) bool { return slices.Contains(s.Capabilities, c) }

// The body of the one `checks.state` doc. The id is home.
//
//contract:ci
type CIStateDoc struct {
	// The time of the last change of the CI data in the app.
	AsOf   time.Time `json:"asOf"`
	Source CISource  `json:"source"`
	// True when the remaining quota is below 10 % of the limit.
	Degraded bool          `json:"degraded"`
	Budget   *CIBudget     `json:"budget,omitempty"`
	Repos    []CIRepoState `json:"repos"`
}

// CIFreshness is in each answer. The JSON is flat.
type CIFreshness struct {
	// The time of the last change of the CI data in the app.
	AsOf   time.Time `json:"asOf"`
	Source CISource  `json:"source"`
	// True when the data may be out of date.
	Stale bool `json:"stale"`
	// True when the remaining quota is below 10 % of the limit.
	Degraded bool `json:"degraded"`
}

// One run in an answer.
//
//contract:ci
type CIRunView struct {
	ID         string          `json:"id"`
	Attempt    int             `json:"attempt"`
	Name       string          `json:"name"`
	Workflow   string          `json:"workflow,omitempty"`
	Status     string          `json:"status" contract:"ref=CIRunStatus"`
	Conclusion string          `json:"conclusion,omitempty"`
	Branch     string          `json:"branch"`
	SHA        string          `json:"sha"`
	Event      string          `json:"event"`
	URL        string          `json:"url"`
	StartedAt  string          `json:"startedAt,omitempty"`
	UpdatedAt  string          `json:"updatedAt"`
	DurationS  int             `json:"durationS,omitempty"`
	ETAS       int             `json:"etaS,omitempty"`
	Jobs       []CIJob         `json:"jobs,omitempty"`
	Failures   []CIFailureView `json:"failures,omitempty"`
	// A list of runs has the next six fields.
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
	// The title of the run on the code host.
	Title string `json:"title,omitempty"`
	Item  string `json:"item,omitempty"`
	// The user ignores this failed or stuck attempt.
	Ignored bool `json:"ignored,omitempty"`
	// The daemon marks the workflow of this run as flaky.
	Flaky bool `json:"flaky,omitempty"`
}

// The answer of GET /v1/ci/status and GET /v1/ci/wait. Each answer type repeats the freshness fields (asOf,
// source, stale, degraded). `state` is `failure` also while a run runs, when one of its jobs has failed.
//
//contract:ci
type CIRollup struct {
	Repo  string        `json:"repo"`
	Ref   string        `json:"ref"`
	SHA   string        `json:"sha,omitempty"`
	PR    int           `json:"pr,omitempty"`
	State CIRollupState `json:"state"`
	// True when no run or check can change the state. In an answer of GET /v1/ci/wait, also true when the wait
	// ends at a failure before the end (`until`).
	Done bool `json:"done"`
	// Opaque text. It changes when the rollup changes. `wait` uses it as `since`.
	Rev    string      `json:"rev"`
	Runs   []CIRunView `json:"runs"`
	Checks []CICheck   `json:"checks"`
	CIFreshness
}

// The answer of a list of runs.
//
//contract:ci
type CIRunsPage struct {
	Repo string      `json:"repo"`
	Runs []CIRunView `json:"runs"`
	CIFreshness
}

// The answer for one run.
//
//contract:ci
type CIRunAnswer struct {
	Run CIRunView `json:"run"`
	CIFreshness
}

// The failures of one attempt.
//
//contract:ci
type CIFailuresAnswer struct {
	Repo     string          `json:"repo"`
	Run      string          `json:"run"`
	Attempt  int             `json:"attempt"`
	Failures []CIFailureView `json:"failures"`
	CIFreshness
}

// The tail of a job log.
//
//contract:ci
type CILogView struct {
	Repo  string   `json:"repo"`
	JobID string   `json:"jobId"`
	Run   string   `json:"run,omitempty"`
	Lines []string `json:"lines"`
	// True when the job is completed and the log will not change.
	Complete bool `json:"complete"`
	// True when the log has more lines than the answer.
	Truncated bool `json:"truncated"`
	Cached    bool `json:"cached"`
	CIFreshness
}

// A workflow or a pipeline definition.
//
//contract:ci
type CIWorkflow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// From Swift Pipeline.path. Empty when the vendor gives none.
	Path string `json:"path,omitempty"`
	// The app does not read the workflow state now.
	State string `json:"state,omitempty"`
}

// The workflows of a repo.
//
//contract:ci
type CIWorkflows struct {
	Repo      string       `json:"repo"`
	Workflows []CIWorkflow `json:"workflows"`
	CIFreshness
}

// P2. The args of the write actions ci.rerun, ci.rerunJob, ci.cancel, ci.dispatch and ci.approve.
//
//contract:ci
type CIActionRequest struct {
	Repo         string            `json:"repo"`
	Run          string            `json:"run,omitempty"`
	Job          string            `json:"job,omitempty"`
	FailedOnly   bool              `json:"failedOnly,omitempty"`
	Workflow     string            `json:"workflow,omitempty"`
	Ref          string            `json:"ref,omitempty"`
	Inputs       map[string]string `json:"inputs,omitempty"`
	Environments []string          `json:"environments,omitempty"`
	Comment      string            `json:"comment,omitempty"`
	Agent        string            `json:"agent,omitempty"`
}

// P2. The data of an ok result of a write action.
//
//contract:ci
type CIActionResult struct {
	OK bool `json:"ok"`
	// True when the action had nothing to do, for example a rerun of a running attempt.
	Noop    bool       `json:"noop"`
	Summary string     `json:"summary"`
	Run     *CIRunView `json:"run,omitempty"`
	URL     string     `json:"url,omitempty"`
}

// P3. The args of the action ci.explain, plus runId.
// Go-only: the body of POST /v1/ci/runs/{id}/explain, too.
//
//contract:ci
type CIExplainRequest struct {
	Repo    string `json:"repo"`
	Attempt int    `json:"attempt,omitempty" contract:"minimum=1"`
	// A job id. Default the first failed job.
	Job string `json:"job,omitempty"`
	// Ask the AI engine again. The daemon allows it once in 10 minutes for each run attempt.
	Force bool `json:"force,omitempty"`
	// "<harness> <session>".
	Agent string `json:"agent,omitempty"`
}

// P3. The data of an ok result of ci.explain: the cause of a failed run.
//
//contract:ci
type CIExplanation struct {
	Repo       string    `json:"repo"`
	Run        string    `json:"run"`
	Attempt    int       `json:"attempt" contract:"minimum=1"`
	Job        string    `json:"job,omitempty"`
	Cause      string    `json:"cause"`
	Fix        string    `json:"fix"`
	Confidence string    `json:"confidence" contract:"enum=low|medium|high"`
	At         time.Time `json:"at"`
	// cache: a saved explanation. ai: the engine just ran.
	Source string `json:"source" contract:"enum=cache|ai"`
}

// P3. One commit that an agent waits on. The home daemon keeps the list and polls these commits at the active
// interval. The daemon always sets `expiresAt`.
//
//contract:ci
type CIWatch struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
	// Seconds.
	TTL       int        `json:"ttl" contract:"minimum=1"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// `<repo>@<sha or ref>`.
	ID        string     `json:"id,omitempty"`
	SHA       string     `json:"sha,omitempty"`
	Branch    string     `json:"branch,omitempty"`
	PR        int        `json:"pr,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
	// The machine that asked.
	Machine string `json:"machine,omitempty"`
}

// P3. The agent session that gets the result of a wait. At least one of `session` and `paneKey`.
//
//contract:ci
//contract:raw {"anyOf": [{"required": ["session"]}, {"required": ["paneKey"]}]}
type CINotifyTarget struct {
	// The OVERSIRE_SESSION id.
	Session string `json:"session,omitempty"`
	// The ORCA_PANE_KEY of an Orca pane.
	PaneKey        string `json:"paneKey,omitempty"`
	Harness        string `json:"harness,omitempty"`
	HarnessSession string `json:"harnessSession,omitempty"`
}

// CIWaitUntil tells when a wait ends.
type CIWaitUntil string

const (
	CIUntilJob CIWaitUntil = "job"
	CIUntilRun CIWaitUntil = "run"
	CIUntilAll CIWaitUntil = "all"
)

var ErrBadCIUntil = errors.New("Give until as job, run or all.") //nolint:staticcheck // a person reads the text

// ParseCIWaitUntil gives the value of s. An empty text gives CIUntilJob.
func ParseCIWaitUntil(s string) (CIWaitUntil, error) {
	switch u := CIWaitUntil(s); u {
	case "":
		return CIUntilJob, nil
	case CIUntilJob, CIUntilRun, CIUntilAll:
		return u, nil
	}
	return "", ErrBadCIUntil
}

// CIFailedConclusion tells if a run or job conclusion is a failure. A cancelled job is not.
func CIFailedConclusion(c string) bool {
	return c == "failure" || c == "timed_out" || c == "startup_failure"
}

// errorMark starts an error line in a log of GitHub Actions.
const errorMark = "##[error]"

var exitCodeOnly = regexp.MustCompile(`^Process completed with exit code \d+\.?$`)

// IsErrorLine tells that a log line looks like an error.
func IsErrorLine(line string) bool {
	l := strings.ToLower(line)
	return strings.HasPrefix(line, errorMark) || strings.Contains(l, "error:") || strings.HasPrefix(l, "fail") ||
		strings.Contains(l, "--- fail") || strings.Contains(l, "panic:") || strings.Contains(l, "exit code 1")
}

// ErrorLine gives the first text that tells why the jobs failed, on one line: a message, else an error line of the
// log. A message with only the exit code tells nothing. No such text: "".
func ErrorLine(list []CIFailureView) string {
	for _, f := range list {
		logs := slices.DeleteFunc(slices.Clone(f.LogTail), func(l string) bool { return !IsErrorLine(l) })
		for _, text := range slices.Concat(f.Messages, logs) {
			line := strings.Join(strings.Fields(strings.TrimPrefix(text, errorMark)), " ")
			if line != "" && !exitCodeOnly.MatchString(line) {
				return line
			}
		}
	}
	return ""
}

// FailedJobs gives the failed jobs of the run, in their order.
func (r CIRunView) FailedJobs() []CIJob {
	var out []CIJob
	for _, j := range r.Jobs {
		if CIFailedConclusion(j.Conclusion) {
			out = append(out, j)
		}
	}
	return out
}

// P3. The body of POST /v1/ci/watches. With `notify`, the local daemon sends the result into the agent session
// (POST /v1/ci/notify). The default of `until` is `job`.
//
//contract:ci
type CIWatchRequest struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
	// Seconds. The default is 1800.
	TTL int `json:"ttl,omitempty" contract:"minimum=60 maximum=7200"`
	// When the wait of POST /v1/ci/notify ends. `job` (the default): at the first failed job, also while other
	// jobs run. `run`: at the first failed run. `all`: when all runs and checks end. POST /v1/ci/watches ignores
	// it.
	Until  CIWaitUntil     `json:"until,omitempty" contract:"type=string"`
	Notify *CINotifyTarget `json:"notify,omitempty"`
}

// P3. The answer of POST /v1/ci/watches and POST /v1/ci/notify. `done: true` means the rollup has ended already:
// the daemon keeps no watch and sends nothing.
//
//contract:ci
type CIWatchAnswer struct {
	Watch  *CIWatch  `json:"watch,omitempty"`
	Rollup *CIRollup `json:"rollup,omitempty"`
	Done   bool      `json:"done"`
	Notify string    `json:"notify,omitempty" contract:"enum=queued|done type=string"`
}

// FeedDoc is one CI document that changed. A nil Body: the document is gone.
type FeedDoc struct {
	Kind, ID string
	Body     json.RawMessage
}
