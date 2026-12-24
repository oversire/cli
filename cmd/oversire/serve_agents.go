package main

import (
	"github.com/oversire/cli/accountimport"
	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agentaccount"
	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/prices"
)

// addAgentActions adds the actions of the agents, the accounts, the limits, the prices and the time ties.
func addAgentActions(acts *action.Book, self func() string, catalog *agents.Catalog, defs *agentaccount.Defs, limits *agentaccount.Routes,
	imports *accountimport.Routes, book *prices.Book, ties *events.Routes) {
	acts.Add(catalog.Actions(self)...)
	acts.Add(defs.Actions()...)
	acts.Add(limits.Actions()...)
	acts.Add(imports.Actions()...)
	acts.Add(book.Actions()...)
	acts.Add(ties.Actions()...)
}
