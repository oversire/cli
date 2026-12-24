package main

import (
	"context"
	"fmt"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

// openRunbooks makes the runbook definitions of the home, and their actions with those of the project settings
// (OVERSIRE-1277). engine gives the runs of this machine and lanes the queue: both exist after the start of serve.
func openRunbooks(ctx context.Context, book *settings.Book, src settings.ProjectSources, shared *agents.Catalog, engine func() *runbook.Engine,
	lanes func() ([]wire.QueueLane, error), machine string, rows settings.Rows) (*runbook.Definitions, []action.Spec) {
	projects := settings.NewProjectActions(book, src)
	var books *runbook.Definitions
	books = runbook.NewDefinitions(runbook.DefOptions{Settings: book, Projects: projects, Tracked: src.Projects, Machine: machine, Rows: rows,
		Agents: func() []string { return src.Agents(ctx) },
		MakeAgent: func(_ context.Context, who server.Who, d wire.AgentDef) error {
			_, err := shared.Put(d, who)
			return err
		},
		InUse: func(_ context.Context, id string) error {
			for _, r := range engine().List("") {
				if r.State.Open() && r.Runbook.ID == id {
					return fmt.Errorf("%s has an open run of %s. Stop the run first.", r.Item.Key, r.Runbook.Name)
				}
			}
			all, err := lanes()
			if err != nil {
				return err
			}
			for _, l := range all {
				for _, e := range l.Entries {
					if e.Runbook != id {
						continue
					}
					b, err := books.Find(id)
					if err != nil {
						return err
					}
					return fmt.Errorf("%s waits in the queue with %s.", e.Key, b.Name)
				}
			}
			return nil
		},
	})
	return books, append(projects.Actions(), books.Actions()...)
}
