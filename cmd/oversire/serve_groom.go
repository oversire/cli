package main

import (
	"path/filepath"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/groom"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
)

// openGroom makes the Groom writes of the daemon (OVERSIRE-1286). Its journals are in the folder data/groom.
func (c *cli) openGroom(board *work.Board, oplog *homestore.OpLog, device func() string, data string) *groom.Groom {
	app := ""
	if config.Home() == "" {
		app = filepath.Dir(c.paths.Dir)
	}
	journal := groom.NewJournal(filepath.Join(data, "groom"), homestore.NewAdopter(app, filepath.Join(data, "adopted.json")), time.Now)
	return groom.New(board, journal, ai.NewOutputs(homestore.NewCollection[wire.AIOutput](oplog, "ai-outputs", device), time.Now))
}
