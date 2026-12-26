package runbook

import (
	"context"
	"errors"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/flow/launch"
	flow "github.com/oversire/cli/internal/flow/runbook"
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

// RunAsk is what a caller of Start chooses. An empty field takes the default. In is tab or workspace. Root is the
// workspace folder, saved when the project has none.
type RunAsk struct{ Runbook, At, In, Root, Notes, Origin string }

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
	books := s.o.Books
	b, in, err := s.definition(it.Project.Summary.Identifier, a)
	if err != nil {
		return run, err
	}
	if err := s.o.Desk.KeepRoot(ctx, who, it.Project, a.Root); err != nil {
		return run, err
	}
	place, err := s.o.Desk.Place(ctx, who, it, a.Root, in)
	if err != nil {
		return run, err
	}
	req := wire.RunbookStart{Title: it.Item.Title, Repo: place.Root, Runbook: b, Agents: map[string]wire.AgentLaunch{},
		StartAt: a.At, Notes: a.Notes, Origin: a.Origin,
		Item: wire.ItemRef{Project: it.Project.Summary.Ref, ID: it.Item.ID, Key: key, URL: it.Item.URL}}
	for _, step := range b.Steps {
		l, err := s.o.Desk.Agent(books.AgentOf(step.Agent), it.Project, launch.Vars{Name: key, Key: key, Title: it.Item.Title})
		if err != nil {
			return run, action.NotAllowed("%s", err)
		}
		req.Agents[step.Agent] = l
	}
	if place.Tab != nil {
		req.Place, req.Tab = wire.PlaceTab, place.Tab
		// The steps of Plan read the repo in place: they get no work folder.
		if b.ID != flow.PlanBook {
			req.WorkDir = place.WorkDir
		}
	}
	err = s.o.Desk.Call(ctx, s.o.Desk.Machine(), methodPost, "/v1/runbook-runs", req, &run)
	return run, err
}

// definition gives the runbook of a start and the place in lower case. It checks both.
func (s *Starter) definition(project string, a RunAsk) (wire.Runbook, string, error) {
	var none wire.Runbook
	books, id := s.o.Books, a.Runbook
	b, ok := books.Ship(project)
	if id != "" || !ok {
		var err error
		if b, err = books.Find(id); err != nil {
			return none, "", err
		}
	}
	if a.At != "" && b.Step(a.At) == nil {
		return none, "", action.NotAllowed("%s has no step %s.", b.Name, a.At)
	}
	in := strings.ToLower(a.In)
	if in != "" && in != string(wire.PlaceTab) && in != string(wire.PlaceWorkspace) {
		return none, "", errors.New("in is tab or workspace.")
	}
	if err := books.Runnable(b); err != nil {
		return none, "", err
	}
	return b, in, nil
}
