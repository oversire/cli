package main

import (
	"context"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	"github.com/oversire/cli/wire"
)

// openRunbooks makes the runbook definitions of the home, and their actions with those of the project settings
// (OVERSIRE-1277). inUse reads the runs of the group: it works after the start of serve.
func openRunbooks(ctx context.Context, book *settings.Book, src settings.ProjectSources, shared *agents.Catalog, inUse func(ctx context.Context, id string) error,
	machine string, rows settings.Rows) (*runbook.Definitions, []action.Spec) {
	projects := settings.NewProjectActions(book, src)
	books := runbook.NewDefinitions(runbook.DefOptions{Settings: book, Projects: projects, Tracked: src.Projects, Machine: machine, Rows: rows,
		Agents: func() []string { return src.Agents(ctx) },
		MakeAgent: func(_ context.Context, who server.Who, d wire.AgentDef) error {
			_, err := shared.Put(d, who)
			return err
		},
		InUse: inUse,
	})
	return books, append(projects.Actions(), books.Actions()...)
}
