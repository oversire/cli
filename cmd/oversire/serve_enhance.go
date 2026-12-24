package main

import (
	"path/filepath"
	"time"

	"github.com/oversire/cli/enhance"
)

// openEnhance makes the Enhance of the daemon (OVERSIRE-1287). The file of its automatic start is in the folder data.
func openEnhance(o enhance.Options, data string) *enhance.Enhance {
	o.Path, o.Now = filepath.Join(data, "enhance.json"), time.Now
	return enhance.New(o)
}
