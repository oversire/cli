package ci

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// writes gives the POST routes. Each one runs an action. A daemon credential is let in: a member daemon forwards
// the request of its CLI with it.
func (r *Routes) writes() []server.Route {
	run := func(in *wire.CIActionRequest, id string) error { in.Run = id; return nil }
	return []server.Route{
		{Pattern: "POST /v1/ci/runs/{id}/rerun", Access: server.Member, Handle: r.write(CallRerun, run)},
		{Pattern: "POST /v1/ci/jobs/{id}/rerun", Access: server.Member, Handle: r.write(CallRerunJob, func(in *wire.CIActionRequest, id string) error {
			if in.Run == "" {
				return invalid("Give the run of job %s.", id)
			}
			in.Job = id
			return nil
		})},
		{Pattern: "POST /v1/ci/runs/{id}/cancel", Access: server.Member, Handle: r.write(CallCancel, run)},
		{Pattern: "POST /v1/ci/dispatch", Access: server.Member, Handle: r.write(CallDispatch, func(in *wire.CIActionRequest, _ string) error {
			if in.Workflow == "" || in.Ref == "" {
				return invalid("Give the workflow and the ref.")
			}
			return nil
		})},
		{Pattern: "POST /v1/ci/runs/{id}/approve", Access: server.Member, Handle: r.write(CallApprove, run)},
	}
}

// write is the handler of one write route. fill sets the {id} of the path, which wins over the body, and checks the body.
func (r *Routes) write(name string, fill func(in *wire.CIActionRequest, id string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var in wire.CIActionRequest
		if !server.Decode(w, req, action.MaxCallBody, "", &in) {
			return
		}
		repo, err := checkRepo(in.Repo)
		if err == nil {
			err = fill(&in, req.PathValue("id"))
		}
		if err != nil {
			r.fail(w, err)
			return
		}
		st, err := r.x.Repo(repo)
		if err != nil {
			r.fail(w, err)
			return
		}
		in.Repo = st.Repo
		res, err := r.act(req.Context(), name, in, server.WhoCalls(req, r.self().Machine))
		if err != nil {
			r.fail(w, err)
			return
		}
		if (name == CallRerun || name == CallRerunJob) && !res.Noop && res.Run != nil {
			r.x.ExpectAttempt(st.Repo, in.Run, res.Run.Attempt+1)
		}
		server.WriteJSON(w, http.StatusOK, res)
	}
}

// act runs one ci.* write and gives its data. The agent goes in the request, not in the args.
func (r *Routes) act(ctx context.Context, id string, in wire.CIActionRequest, who server.Who) (wire.CIActionResult, error) {
	agent := in.Agent
	in.Agent = ""
	args, err := json.Marshal(in)
	if err != nil {
		return wire.CIActionResult{}, err
	}
	data, err := r.send(ctx, who, id, agent, args)
	if err != nil {
		return wire.CIActionResult{}, err
	}
	var res wire.CIActionResult
	if err := json.Unmarshal(data, &res); err != nil {
		return wire.CIActionResult{}, &RefusedCall{Summary: "OverSire sent no result for " + id + "."}
	}
	return res, nil
}
