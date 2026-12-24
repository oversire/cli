package main

import (
	"time"

	"github.com/oversire/cli/launch"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// openStarts makes the starts of sessions (OVERSIRE-1271). The links of the sessions go to the home store.
func openStarts(o launch.Options, oplog *homestore.OpLog, device func() string) *launch.Desk {
	o.Links, o.Now = homestore.NewCollection[wire.AgentLink](oplog, wire.CollectionAgentLinks, device), time.Now
	return launch.NewDesk(o)
}
