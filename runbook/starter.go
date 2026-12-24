package runbook

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/launch"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// StartOptions holds what a Starter reads and calls.
type StartOptions struct {
	Desk  *launch.Desk
	Board *work.Board
	Books *Definitions
}

// RunAsk is what a caller of Start chooses. An empty field takes the default. In is tab or workspace.
type RunAsk struct{ Runbook, At, In, Notes, Origin string }

// Starter starts runbook runs from the definitions on the sessions machine.
type Starter struct{ o StartOptions }

func NewStarter(o StartOptions) *Starter { return &Starter{o} }

// Start checks the runbook, takes the agents and the place of the item key, and starts the run.
func (s *Starter) Start(ctx context.Context, who server.Who, key string, a RunAsk) (wire.RunbookRun, error) {
	var run wire.RunbookRun
	it, err := s.o.Board.Item(key)
	if err != nil {
		return run, err
	}
	key = it.Item.Key
	books, id := s.o.Books, a.Runbook
	b, ok := books.Ship(it.Project.Summary.Identifier)
	if id != "" || !ok {
		if b, err = books.Find(id); err != nil {
			return run, err
		}
	}
	if a.At != "" && b.Step(a.At) == nil {
		return run, action.NotAllowed("%s has no step %s.", b.Name, a.At)
	}
	in := strings.ToLower(a.In)
	if in != "" && in != string(wire.PlaceTab) && in != string(wire.PlaceWorkspace) {
		return run, action.NotAllowed("in is tab or workspace.")
	}
	check, agents := books.checker()
	if errs := lines(check(b), levelError); errs != "" {
		return run, action.NotAllowed("%s has problems.\n%s", b.Name, errs)
	}
	place, err := s.o.Desk.Place(ctx, who, it, "", in)
	if err != nil {
		return run, err
	}
	req := wire.RunbookStart{Title: it.Item.Title, Repo: place.Root, Runbook: b, Agents: map[string]wire.AgentLaunch{},
		StartAt: a.At, Notes: a.Notes, Origin: a.Origin,
		Item: wire.ItemRef{Project: it.Project.Summary.Ref, ID: it.Item.ID, Key: key, URL: it.Item.URL}}
	for _, step := range b.Steps {
		// An agent that does not exist runs the default agent under its own name (OVERSIRE-1080).
		name := step.Agent
		if !slices.Contains(agents, name) {
			name = books.o.Settings.Now().Projects.Runtime.Agent
		}
		l, err := s.o.Desk.Agent(name, it.Project, launch.Vars{Name: key, Key: key, Title: it.Item.Title})
		if err != nil {
			return run, action.NotAllowed("%s", err)
		}
		req.Agents[step.Agent] = l
	}
	if place.Tab != nil {
		req.Place, req.Tab = wire.PlaceTab, place.Tab
		// The steps of Plan read the repo in place: they get no work folder.
		if b.ID != planBook {
			req.WorkDir = place.WorkDir
		}
	}
	err = s.o.Desk.Call(ctx, s.o.Desk.Machine(), http.MethodPost, "/v1/runbook-runs", req, &run)
	return run, err
}
