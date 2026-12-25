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
// (OVERSIRE-1277). inUse reads the runs of the group and lanes the queue: both work after the start of serve.
func openRunbooks(ctx context.Context, book *settings.Book, src settings.ProjectSources, shared *agents.Catalog, inUse func(ctx context.Context, id string) error,
	lanes func() ([]wire.QueueLane, error), machine string, rows settings.Rows) (*runbook.Definitions, []action.Spec) {
	projects := settings.NewProjectActions(book, src)
	var books *runbook.Definitions
	books = runbook.NewDefinitions(runbook.DefOptions{Settings: book, Projects: projects, Tracked: src.Projects, Machine: machine, Rows: rows,
		Agents: func() []string { return src.Agents(ctx) },
		MakeAgent: func(ctx context.Context, who server.Who, d wire.AgentDef) error {
			_, err := shared.Put(ctx, d, who)
			return err
		},
		InUse: func(ctx context.Context, id string) error {
			if err := inUse(ctx, id); err != nil {
				return err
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
