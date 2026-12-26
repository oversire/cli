package ci

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
)

const (
	explainWindow = 10 * time.Minute
	outputsKind   = "ai-outputs"
)

var ErrNotFailed = errors.New("the run did not fail")

// RunFinder reads the index (*Index).
type RunFinder interface {
	Repo(repo string) (checks.CIRepoState, error)
	RunAnswer(repo, id string, attempt int) (checks.CIRunAnswer, error)
	Stored(repo, id string) (checks.CIRun, bool, error)
	SourceMachine() string
}

// OutputReader reads the shared AI results of the home store (the op log of the fleet).
type OutputReader interface {
	Record(collection, id string) (json.RawMessage, bool, error)
}

// explainFlight is one explain call that other requests for the same run attempt wait for.
type explainFlight struct {
	done chan struct{}
	res  checks.CIExplanation
	err  error
}

// Causer runs the AI job of the daemon while the daemon owns the automatic work.
type Causer interface {
	Owns() bool
	// Explain saves the result. auto: a job asked, not a person.
	Explain(ctx context.Context, run checks.CIRun, repo, job string, auto bool) (checks.CIExplanation, error)
}

// NoEngine is the error of a Causer when no AI engine can take the task, and AIFailed when the AI gave no cause.
// The text is for the user.
type (
	NoEngine string
	AIFailed string
)

func (e NoEngine) Error() string { return string(e) }
func (e AIFailed) Error() string { return string(e) }

// Explainer gives the cause of a failed run. It reads the shared cache first. On a miss, the daemon runs the AI
// job. When it does not own the automatic work, the ci.explain call tells what to do.
type Explainer struct {
	appCalls
	runs    RunFinder
	outputs OutputReader
	cause   Causer
	lim     *Limiter

	mu      sync.Mutex
	flights map[string]*explainFlight
}

// NewExplainer makes an Explainer. lim holds the window of `force`.
func NewExplainer(runs RunFinder, outputs OutputReader, calls Calls, cause Causer, lim *Limiter, self func() fleet.GroupMember) *Explainer {
	return &Explainer{appCalls: appCalls{calls: calls, self: self}, runs: runs, outputs: outputs, cause: cause, lim: lim,
		flights: map[string]*explainFlight{}}
}

// SourceMachine gives the machine of the source app, for the texts.
func (e *Explainer) SourceMachine() string { return e.runs.SourceMachine() }

// Saved gives the explanation that the home store has. It starts no AI job. A run that did not fail has none.
func (e *Explainer) Saved(runID string, req checks.CIExplainRequest) (checks.CIExplanation, bool, error) {
	run, req, err := e.failedRun(runID, req)
	if errors.Is(err, ErrNotFailed) {
		return checks.CIExplanation{}, false, nil
	}
	if err != nil {
		return checks.CIExplanation{}, false, err
	}
	return savedExplanation(e.outputs, run.URL, run.ID, req)
}

// Explain gives the explanation of a run attempt. Without `force`, a saved explanation is enough.
func (e *Explainer) Explain(ctx context.Context, runID string, req checks.CIExplainRequest) (checks.CIExplanation, error) {
	run, req, err := e.failedRun(runID, req)
	if err != nil {
		return checks.CIExplanation{}, err
	}
	return e.once(ctx, run, req, false)
}

// failedRun finds the failed attempt of the request. It gives the run of the attempt, and the request with the repo
// name and the attempt number.
func (e *Explainer) failedRun(runID string, req checks.CIExplainRequest) (checks.CIRun, checks.CIExplainRequest, error) {
	none := checks.CIRun{}
	repo, err := CheckRepo(req.Repo)
	if err != nil {
		return none, req, err
	}
	st, err := e.runs.Repo(repo)
	if err != nil {
		return none, req, err
	}
	ans, err := e.runs.RunAnswer(st.Repo, runID, req.Attempt)
	if err != nil {
		return none, req, err
	}
	a := ans.Run
	if a.Status != "completed" || a.Conclusion != "failure" {
		return none, req, textError{ErrNotFailed, "Run " + runID + " did not fail."}
	}
	run, _, err := e.runs.Stored(st.Repo, runID)
	if err != nil {
		return none, req, err
	}
	// The stored run is the newest attempt. The request can name an older one.
	run.ID, run.Attempt, run.Status, run.Conclusion, run.URL = runID, a.Attempt, a.Status, a.Conclusion, a.URL
	req.Repo, req.Attempt = st.Repo, a.Attempt
	return run, req, nil
}

// Auto explains a failed run that no person asked about. It shares the call and the cache with the requests.
// It does nothing while the app has the automatic work.
func (e *Explainer) Auto(ctx context.Context, repo string, run checks.CIRun) error {
	if !e.cause.Owns() {
		return nil
	}
	run.Attempt = max(run.Attempt, 1)
	_, err := e.once(ctx, run, checks.CIExplainRequest{Repo: repo, Attempt: run.Attempt}, true)
	return err
}

// once runs explain for the run attempt. A request that comes while one runs waits for the same answer.
func (e *Explainer) once(ctx context.Context, run checks.CIRun, req checks.CIExplainRequest, auto bool) (checks.CIExplanation, error) {
	key := req.Repo + "#" + run.ID + "#" + strconv.Itoa(run.Attempt)
	e.mu.Lock()
	f, running := e.flights[key]
	if !running {
		f = &explainFlight{done: make(chan struct{})}
		e.flights[key] = f
	}
	e.mu.Unlock()
	if !running {
		owns, work := e.cause.Owns(), ctx
		// The job of the daemon goes on when the request ends, so its answer goes to the cache.
		if owns {
			work = context.WithoutCancel(ctx)
		}
		go func() {
			f.res, f.err = e.explain(work, key, run, req, owns, auto)
			e.mu.Lock()
			delete(e.flights, key)
			e.mu.Unlock()
			close(f.done)
		}()
	}
	select {
	case <-f.done:
		return f.res, f.err
	case <-ctx.Done():
		return checks.CIExplanation{}, ctx.Err()
	}
}

func (e *Explainer) explain(ctx context.Context, key string, run checks.CIRun, req checks.CIExplainRequest, owns, auto bool) (checks.CIExplanation, error) {
	if !req.Force {
		if res, ok, err := savedExplanation(e.outputs, run.URL, run.ID, req); err != nil || ok {
			return res, err
		}
	} else if retry, ok := e.lim.Allow("explain:" + key); !ok {
		return checks.CIExplanation{}, &TooSoonError{retry: retry, window: e.lim.Window(), what: "explanation"}
	}
	var res checks.CIExplanation
	var err error
	if owns {
		res, err = e.cause.Explain(ctx, run, req.Repo, req.Job, auto)
	} else {
		res, err = e.askApp(ctx, run.ID, req)
	}
	if err != nil {
		e.lim.Forget("explain:" + key)
	}
	return res, err
}

func (e *Explainer) askApp(ctx context.Context, runID string, req checks.CIExplainRequest) (checks.CIExplanation, error) {
	args := map[string]any{"repo": req.Repo, "runId": runID, "attempt": req.Attempt}
	if req.Job != "" {
		args["job"] = req.Job
	}
	if req.Force {
		args["force"] = true
	}
	data, err := e.callAs(ctx, "ci.explain", args, req.Agent)
	if err != nil {
		return checks.CIExplanation{}, err
	}
	var res checks.CIExplanation
	if err := json.Unmarshal(data, &res); err != nil || res.Cause == "" {
		return checks.CIExplanation{}, &RefusedCall{Summary: "OverSire sent no explanation for run " + runID + "."}
	}
	if res.Source == "" {
		res.Source = "ai"
	}
	return res, nil
}

// savedExplanation reads the explanation of a run attempt from the home store.
func savedExplanation(outputs OutputReader, runURL, runID string, req checks.CIExplainRequest) (checks.CIExplanation, bool, error) {
	rec, ok, err := outputs.Record(outputsKind, "ci-explanation:"+runURL+"#"+strconv.Itoa(req.Attempt))
	if err != nil || !ok {
		return checks.CIExplanation{}, false, err
	}
	var out struct {
		Body struct {
			Cause      string    `json:"cause"`
			Fix        string    `json:"fix"`
			Confidence string    `json:"confidence"`
			At         time.Time `json:"at"`
		} `json:"body"`
	}
	if json.Unmarshal(rec, &out) != nil || out.Body.Cause == "" {
		return checks.CIExplanation{}, false, nil
	}
	b := out.Body
	return checks.CIExplanation{Repo: req.Repo, Run: runID, Attempt: req.Attempt, Cause: b.Cause, Fix: b.Fix, Confidence: b.Confidence, At: b.At, Source: "cache"}, true, nil
}
