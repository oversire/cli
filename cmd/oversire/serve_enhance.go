package main

import (
	"path/filepath"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/enhance"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// openEnhance makes the Enhance of the daemon (OVERSIRE-1287). The file of its automatic start is in the folder data.
func openEnhance(o enhance.Options, oplog *homestore.OpLog, device func() string, data string) *enhance.Enhance {
	o.Reviews = ai.NewOutputs(homestore.NewCollection[wire.AIOutput](oplog, "ai-outputs", device), time.Now)
	o.Path, o.Now = filepath.Join(data, "enhance.json"), time.Now
	return enhance.New(o)
}
