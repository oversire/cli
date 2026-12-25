package main

import (
	"path/filepath"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/groom"
	"github.com/oversire/cli/internal/core/config"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// openGroom makes the Groom writes and runs of the daemon (OVERSIRE-1286). Its journals are in the folder data/groom.
// It sets the reviews, the writes and the files of o.
func (c *cli) openGroom(o groom.RunOptions, oplog *homestore.OpLog, device func() string, data string) (*groom.Groom, *groom.Runs) {
	app := ""
	if config.Home() == "" {
		app = filepath.Dir(c.paths.Dir)
	}
	journal := groom.NewJournal(filepath.Join(data, "groom"), homestore.NewAdopter(app, filepath.Join(data, "adopted.json")), time.Now)
	o.Reviews = ai.NewOutputs(homestore.NewCollection[wire.AIOutput](oplog, "ai-outputs", device), time.Now)
	o.Files, o.Now = filepath.Join(data, "files"), time.Now
	o.Writes = groom.New(o.Board, journal, o.Reviews)
	return o.Writes, groom.NewRuns(o)
}
