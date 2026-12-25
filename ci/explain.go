package ci

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/appcall"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	explainWindow = 10 * time.Minute
	explainBody   = 4096
	outputsKind   = "ai-outputs"
)

var ErrNotFailed = errors.New("the run did not fail")

// RunFinder reads the index (*Index).
type RunFinder interface {
	Repo(repo string) (wire.CIRepoState, error)
	RunAnswer(repo, id string, attempt int) (wire.CIRunAnswer, error)
	Stored(repo, id string) (wire.CIRun, bool, error)
	SourceMachine() string
}

// OutputReader reads the shared AI results of the home store (*store.OpLog).
type OutputReader interface {
	Record(collection, id string) (json.RawMessage, bool, error)
}

// explainFlight is one explain call that other requests for the same run attempt wait for.
type explainFlight struct {
	done chan struct{}
	res  wire.CIExplanation
	err  error
}

// Causer runs the AI job of the daemon while the daemon owns the automatic work.
type Causer interface {
	Owns() bool
	// Explain saves the result. auto: a job asked, not a person.
	Explain(ctx context.Context, run wire.CIRun, repo, job string, auto bool) (wire.CIExplanation, error)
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
// job, or it asks the source app when the app has the automatic work.
type Explainer struct {
	app
	runs    RunFinder
	outputs OutputReader
	cause   Causer
	lim     *Limiter

	mu      sync.Mutex
	flights map[string]*explainFlight
}

// NewExplainer makes an Explainer. lim holds the window of `force`.
func NewExplainer(runs RunFinder, outputs OutputReader, calls Caller, cause Causer, lim *Limiter, self func() wire.GroupMember) *Explainer {
	return &Explainer{app: app{calls: calls, self: self}, runs: runs, outputs: outputs, cause: cause, lim: lim,
		flights: map[string]*explainFlight{}}
}

// Routes gives the explain routes. A member daemon sends each request to home.
func (e *Explainer) Routes(fwd *Forward) []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/ci/runs/{id}/explain", Access: server.Member, Handle: fwd.Wrap(e.saved)},
		{Pattern: "POST /v1/ci/runs/{id}/explain", Access: server.Member, Handle: fwd.Wrap(e.handle)},
	}
}

// saved gives the explanation that the home store has. It starts no AI job.
func (e *Explainer) saved(w http.ResponseWriter, r *http.Request) {
	q := query{r.URL.Query()}
	att, err := q.intIn("attempt", 0, 1, math.MaxInt32)
	if err != nil {
		e.fail(w, err)
		return
	}
	id := r.PathValue("id")
	run, req, err := e.failedRun(id, wire.CIExplainRequest{Repo: q.Get("repo"), Attempt: att, Job: q.Get("job")})
	var res wire.CIExplanation
	var ok bool
	if err == nil {
		res, ok, err = savedExplanation(e.outputs, run.URL, run.ID, req)
	}
	switch {
	case errors.Is(err, ErrNotFailed), err == nil && !ok:
		server.WriteError(w, http.StatusNotFound, "Run "+id+" has no saved explanation.")
	case err != nil:
		e.fail(w, err)
	default:
		server.WriteJSON(w, http.StatusOK, res)
	}
}

func (e *Explainer) handle(w http.ResponseWriter, r *http.Request) {
	var req wire.CIExplainRequest
	if !server.Decode(w, r, explainBody, "", &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), appcall.Wait)
	defer cancel()
	res, err := e.Explain(ctx, r.PathValue("id"), req)
	if err != nil {
		e.fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, res)
}

func (e *Explainer) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		server.WriteError(w, http.StatusGatewayTimeout, "The AI did not answer in 60 s. Ask again in a minute. The answer is then in the cache.")
		return
	}
	if errors.As(err, new(AIFailed)) {
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if errors.Is(err, ErrNotFailed) || errors.As(err, new(NoEngine)) {
		server.WriteError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	failWith(w, err, e.runs.SourceMachine())
}

// Explain gives the explanation of a run attempt. Without `force`, a saved explanation is enough.
func (e *Explainer) Explain(ctx context.Context, runID string, req wire.CIExplainRequest) (wire.CIExplanation, error) {
	run, req, err := e.failedRun(runID, req)
	if err != nil {
		return wire.CIExplanation{}, err
	}
	return e.once(ctx, run, req, false)
}

// failedRun finds the failed attempt of the request. It gives the run of the attempt, and the request with the repo
// name and the attempt number.
func (e *Explainer) failedRun(runID string, req wire.CIExplainRequest) (wire.CIRun, wire.CIExplainRequest, error) {
	none := wire.CIRun{}
	repo, err := checkRepo(req.Repo)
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
func (e *Explainer) Auto(ctx context.Context, repo string, run wire.CIRun) error {
	if !e.cause.Owns() {
		return nil
	}
	run.Attempt = max(run.Attempt, 1)
	_, err := e.once(ctx, run, wire.CIExplainRequest{Repo: repo, Attempt: run.Attempt}, true)
	return err
}

// once runs explain for the run attempt. A request that comes while one runs waits for the same answer.
func (e *Explainer) once(ctx context.Context, run wire.CIRun, req wire.CIExplainRequest, auto bool) (wire.CIExplanation, error) {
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
		return wire.CIExplanation{}, ctx.Err()
	}
}

func (e *Explainer) explain(ctx context.Context, key string, run wire.CIRun, req wire.CIExplainRequest, owns, auto bool) (wire.CIExplanation, error) {
	if !req.Force {
		if res, ok, err := savedExplanation(e.outputs, run.URL, run.ID, req); err != nil || ok {
			return res, err
		}
	} else if retry, ok := e.lim.Allow("explain:" + key); !ok {
		return wire.CIExplanation{}, tooSoonError{retry: retry, window: e.lim.Window(), what: "explanation"}
	}
	var res wire.CIExplanation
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

func (e *Explainer) askApp(ctx context.Context, runID string, req wire.CIExplainRequest) (wire.CIExplanation, error) {
	args := map[string]any{"repo": req.Repo, "runId": runID, "attempt": req.Attempt}
	if req.Job != "" {
		args["job"] = req.Job
	}
	if req.Force {
		args["force"] = true
	}
	data, err := e.callAs(ctx, "ci.explain", args, req.Agent)
	if err != nil {
		return wire.CIExplanation{}, err
	}
	var res wire.CIExplanation
	if err := json.Unmarshal(data, &res); err != nil || res.Cause == "" {
		return wire.CIExplanation{}, &appError{status: wire.AppCallFailed, summary: "The OverSire app sent no explanation for run " + runID + "."}
	}
	if res.Source == "" {
		res.Source = "ai"
	}
	return res, nil
}

// Actions gives the explain operations for the table of the daemon. run.explain is the old id of ci.explain.
func (e *Explainer) Actions() []action.Spec {
	spec := action.Spec{ID: "ci.explain", Title: "Explain failure", Kind: action.Change, Command: "ci explain", Run: e.explainAction,
		Help: "Explains a failed run: cause, fix and confidence. It uses the AI engine of the user.",
		Args: []action.Arg{
			{Name: "repo", Type: action.String, Required: true, Help: "owner/name."},
			{Name: "runId", Type: action.String, Required: true, Help: "The run id."},
			{Name: "attempt", Type: action.Int, Help: "The attempt. Default the newest."},
			{Name: "job", Type: action.String, Help: "A job id. Default the first failed job."},
			{Name: "force", Type: action.Bool, Help: "Ask the AI engine again."},
		}}
	old := spec
	old.ID, old.Command, old.AppOnly = "run.explain", "", "copy of `ci explain`"
	return []action.Spec{spec, old}
}

func (e *Explainer) explainAction(ctx context.Context, call action.Call) (action.Answer, error) {
	var args struct {
		RunID string `json:"runId"`
		wire.CIExplainRequest
	}
	if err := call.Decode(&args); err != nil {
		return action.Answer{}, err
	}
	if args.Repo == "" || args.RunID == "" {
		return action.Answer{}, action.NotAllowed("Give the repo and the run id.")
	}
	if call.Who.Type == wire.ActorAgent {
		args.Agent = call.Who.Name
	}
	res, err := e.Explain(ctx, args.RunID, args.CIExplainRequest)
	if errors.As(err, new(NoEngine)) || errors.As(err, new(*server.Refusal)) {
		return action.Answer{}, action.NotAllowed("%s", err)
	}
	if err != nil {
		return action.Answer{}, action.Refuse(err, ErrNotFailed, ErrUntracked, ErrTooSoon)
	}
	return action.Answer{Summary: "Cause: " + res.Cause + "\nFix: " + res.Fix + "\nConfidence: " + res.Confidence, Data: res}, nil
}

// savedExplanation reads the explanation of a run attempt from the home store.
func savedExplanation(outputs OutputReader, runURL, runID string, req wire.CIExplainRequest) (wire.CIExplanation, bool, error) {
	rec, ok, err := outputs.Record(outputsKind, "ci-explanation:"+runURL+"#"+strconv.Itoa(req.Attempt))
	if err != nil || !ok {
		return wire.CIExplanation{}, false, err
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
		return wire.CIExplanation{}, false, nil
	}
	b := out.Body
	return wire.CIExplanation{Repo: req.Repo, Run: runID, Attempt: req.Attempt, Cause: b.Cause, Fix: b.Fix, Confidence: b.Confidence, At: b.At, Source: "cache"}, true, nil
}
