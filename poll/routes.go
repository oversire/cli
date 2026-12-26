package poll

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	webserver "github.com/oversire/cli/internal/server"
	engine "github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Routes serves /v1/vendor-data.
type Routes struct {
	p   *Poller
	h   *engine.Handover
	fwd *webserver.Forward
}

func NewRoutes(p *Poller, h *engine.Handover, fwd *webserver.Forward) *Routes {
	return &Routes{p: p, h: h, fwd: fwd}
}

// Routes gives the routes. A machine that is not home forwards the read. The refresh is for this machine only:
// a mark names the actor of a row.
func (r *Routes) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/vendor-data", Access: server.Member, Handle: r.fwd.Wrap(r.get)},
		{Pattern: "POST /v1/vendor-data/refresh", Access: server.HostOnly, Handle: r.refresh},
	}
}

func (r *Routes) get(w http.ResponseWriter, _ *http.Request) {
	d := r.h.State()
	server.WriteJSON(w, http.StatusOK, wire.VendorDataState{Ready: d.Ready, Polling: d.Poll, Reader: d.Reader,
		Missing: d.Missing, Accounts: r.p.Accounts()})
}

func (r *Routes) refresh(w http.ResponseWriter, req *http.Request) {
	var in wire.VendorRefresh
	if !server.Decode(w, req, 1<<20, "bad json: ", &in) {
		return
	}
	if !r.h.State().Poll {
		server.WriteError(w, http.StatusConflict, errNotRunning.Error())
		return
	}
	if err := r.resolve(&in); err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	answer, err := r.p.Refresh(req.Context(), in)
	switch {
	case errors.Is(err, errNotRunning):
		server.WriteError(w, http.StatusConflict, err.Error())
	case err != nil:
		server.WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		server.WriteJSON(w, http.StatusOK, answer)
	}
}

// resolve checks a request against the plan. A project with no id is found by its key. A request that names
// nothing gets each project and repo of the plan.
func (r *Routes) resolve(in *wire.VendorRefresh) error {
	for _, m := range in.Marks {
		if m.Kind != "item" && m.Kind != "epic" && m.Kind != "run" {
			return errors.New("The mark kind " + m.Kind + " is not known.")
		}
	}
	plan := r.p.c.Plan()
	if len(in.Projects) == 0 && len(in.Repos) == 0 && len(in.Marks) == 0 {
		for _, p := range plan.Projects {
			in.Projects = append(in.Projects, p.Ref)
		}
		for _, repo := range plan.Repos {
			in.Repos = append(in.Repos, repo.Path)
		}
		return nil
	}
	for i, ref := range in.Projects {
		j := slices.IndexFunc(plan.Projects, func(p Project) bool {
			if ref.ID == "" {
				return strings.EqualFold(p.Identifier, ref.Key)
			}
			return p.Ref.Account == ref.Account && p.Ref.ID == ref.ID
		})
		if j < 0 {
			return errors.New("The plan does not have the project " + strings.TrimSpace(ref.Key+" "+ref.ID) + ".")
		}
		in.Projects[i] = plan.Projects[j].Ref
	}
	for _, repo := range in.Repos {
		if !slices.ContainsFunc(plan.Repos, func(p Repo) bool { return strings.EqualFold(p.Path, repo) }) {
			return errors.New("The plan does not have the repo " + repo + ".")
		}
	}
	return nil
}
