package server

import (
	"context"
	"errors"
	"math"
	"net/http"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// CIExplain serves the explain routes and the explain action.
type CIExplain struct{ e *ci.Explainer }

// NewCIExplain gives the routes and the action of e.
func NewCIExplain(e *ci.Explainer) *CIExplain { return &CIExplain{e: e} }

// Routes gives the explain routes. A member daemon sends each request to home.
func (c *CIExplain) Routes(fwd *Forward) []Route {
	return []Route{
		{Pattern: "GET /v1/ci/runs/{id}/explain", Access: Member, Handle: fwd.Wrap(c.saved)},
		{Pattern: "POST /v1/ci/runs/{id}/explain", Access: Member, Handle: fwd.Wrap(c.explain)},
	}
}

// saved gives the explanation that the home store has. It starts no AI job.
func (c *CIExplain) saved(w http.ResponseWriter, r *http.Request) {
	q := ciQuery{r.URL.Query()}
	att, err := q.intIn("attempt", 0, 1, math.MaxInt32)
	if err != nil {
		c.fail(w, err)
		return
	}
	id := r.PathValue("id")
	res, ok, err := c.e.Saved(id, checks.CIExplainRequest{Repo: q.Get("repo"), Attempt: att, Job: q.Get("job")})
	switch {
	case err != nil:
		c.fail(w, err)
	case !ok:
		WriteError(w, http.StatusNotFound, "Run "+id+" has no saved explanation.")
	default:
		WriteJSON(w, http.StatusOK, res)
	}
}

func (c *CIExplain) explain(w http.ResponseWriter, r *http.Request) {
	var req checks.CIExplainRequest
	if !Decode(w, r, ciExplainBody, "", &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ciExplainWait)
	defer cancel()
	res, err := c.e.Explain(ctx, r.PathValue("id"), req)
	if err != nil {
		c.fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

func (c *CIExplain) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		WriteError(w, http.StatusGatewayTimeout, "The AI did not answer in 60 s. Ask again in a minute. The answer is then in the cache.")
	case errors.As(err, new(ci.AIFailed)):
		WriteError(w, http.StatusBadGateway, err.Error())
	case errors.Is(err, ci.ErrNotFailed) || errors.As(err, new(ci.NoEngine)):
		WriteError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		ciFail(w, err, c.e.SourceMachine())
	}
}

// Actions gives the explain operation for the table of the daemon.
func (c *CIExplain) Actions() []Action {
	return []Action{{ID: "ci.explain", Title: "Explain failure", Kind: ActionChange, Command: "ci explain", Run: c.action,
		Help: "Explains a failed run: cause, fix and confidence. It uses the AI engine of the user.",
		Args: []ActionArg{
			{Name: "repo", Type: ArgString, Required: true, Help: "owner/name."},
			{Name: "runId", Type: ArgString, Required: true, Help: "The run id."},
			{Name: "attempt", Type: ArgInt, Help: "The attempt. Default the newest."},
			{Name: "job", Type: ArgString, Help: "A job id. Default the first failed job."},
			{Name: "force", Type: ArgBool, Help: "Ask the AI engine again."},
		}}}
}

func (c *CIExplain) action(ctx context.Context, call Call) (Answer, error) {
	var args struct {
		RunID string `json:"runId"`
		checks.CIExplainRequest
	}
	if err := call.Decode(&args); err != nil {
		return Answer{}, err
	}
	if args.Repo == "" || args.RunID == "" {
		return Answer{}, NotAllowed("Give the repo and the run id.")
	}
	if call.Who.Type == event.ActorAgent {
		args.Agent = call.Who.Name
	}
	res, err := c.e.Explain(ctx, args.RunID, args.CIExplainRequest)
	switch {
	case errors.As(err, new(ci.NoEngine)), errors.As(err, new(*app.Refusal)),
		errors.Is(err, ci.ErrNotFailed), errors.Is(err, ci.ErrUntracked), errors.Is(err, ci.ErrTooSoon):
		return Answer{}, NotAllowed("%s", err)
	case err != nil:
		return Answer{}, err
	}
	return Answer{Summary: "Cause: " + res.Cause + "\nFix: " + res.Fix + "\nConfidence: " + res.Confidence, Data: res}, nil
}
