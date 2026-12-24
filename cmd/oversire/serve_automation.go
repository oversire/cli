package main

import (
	"path/filepath"
	"time"

	"github.com/oversire/cli/automation"
	"github.com/oversire/cli/config"
	homestore "github.com/oversire/cli/store"
)

// openAutomations makes the automatic jobs of the home daemon and their memory. The keeper runs them while this daemon
// holds the automation lease. appHome is the folder of the daemon in the folder of the app.
func openAutomations(d automation.Deps, data, appHome string) (*automation.Runner, *automation.Memory) {
	appDir := filepath.Dir(appHome)
	if config.Home() != "" {
		appDir = "" // a test daemon takes no file of the app
	}
	d.Memory = automation.NewMemory(filepath.Join(data, "automation"), homestore.NewAdopter(appDir, filepath.Join(data, "adopted.json")))
	var runner *automation.Runner
	d.Since = func() time.Time { return runner.Since() }
	d.Now = time.Now
	guard, epics := automation.NewParentGuard(d), automation.NewEpicClose(d)
	runner = automation.NewRunner(d.Log,
		automation.Job{Name: "parent guard", Look: guard.Look},
		automation.Job{Name: "epic auto-close", Look: epics.Look})
	return runner, d.Memory
}
