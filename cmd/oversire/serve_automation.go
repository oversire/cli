package main

import (
	"context"
	"path/filepath"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/automation"
	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/cleanup"
	"github.com/oversire/cli/config"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/server"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

// automationParts are what the jobs need besides automation.Deps.
type automationParts struct {
	runs    func() map[string][]wire.CIRun
	marks   homestore.Collection[wire.AIOutput]
	watched func(repo string, r wire.CIRun) bool
	rerun   func(context.Context, server.Who, ci.RunAsk) (wire.CIActionResult, error)

	// The write-back, the session summary and the worktree bindings.
	work     func() map[string]automation.WorkState
	web      func() string
	sessions func() []wire.DaemonSession
	history  func(context.Context, wire.DaemonSession, wire.HistoryBudget) (wire.SessionDigest, error)
	ai       *ai.Client
	group    *group.Store
	bindings *binding.Index
	binder   *binding.Binder

	// The clean up of finished items. linked gives the workspace of the last session of an item.
	cleaner *cleanup.Cleaner
	linked  func(key string) (string, bool)
}

// openAutomations makes the automatic jobs of the home daemon and their memory. The keeper runs them while this daemon
// holds the automation lease. appHome is the folder of the daemon in the folder of the app.
func openAutomations(d automation.Deps, data, appHome string, p automationParts) (*automation.Runner, *automation.Memory, *automation.Flaky) {
	appDir := filepath.Dir(appHome)
	if config.Home() != "" {
		appDir = "" // a test daemon takes no file of the app
	}
	d.Memory = automation.NewMemory(filepath.Join(data, "automation"), homestore.NewAdopter(appDir, filepath.Join(data, "adopted.json")))
	var runner *automation.Runner
	d.Since = func() time.Time { return runner.Since() }
	d.Now = time.Now
	guard, epics := automation.NewParentGuard(d), automation.NewEpicClose(d)
	flaky := automation.NewFlaky(d, p.runs, p.marks, p.watched, p.rerun)
	writeBack := automation.NewWriteBack(d, p.work, p.bindings, p.web)
	note := automation.NewSessionNote(d, p.sessions, p.ai, p.history)
	binds := automation.NewBinds(d, p.group, p.bindings, p.binder)
	sweep := automation.NewSweep(d, p.cleaner, p.linked)
	runner = automation.NewRunner(d.Log,
		automation.Job{Name: "parent guard", Look: guard.Look},
		automation.Job{Name: "epic auto-close", Look: epics.Look},
		automation.Job{Name: "flaky re-run", Look: flaky.Look},
		automation.Job{Name: "write-back", Look: writeBack.Look},
		automation.Job{Name: "session summary", Look: note.Look},
		automation.Job{Name: "binds", Look: binds.Look},
		automation.Job{Name: "clean up", Look: sweep.Look})
	return runner, d.Memory, flaky
}
