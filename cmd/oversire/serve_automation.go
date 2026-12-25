package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/automation"
	"github.com/oversire/cli/binding"
	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/cleanup"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/queue"
	"github.com/oversire/cli/runbook"
	"github.com/oversire/cli/server"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
	"github.com/oversire/cli/work"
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

	pilot automation.PilotDeps // without Deps
}

// openAutomations makes the automatic jobs of the home daemon and their memory. The keeper runs them while this daemon
// holds the automation lease. appHome is the folder of the daemon in the folder of the app.
func openAutomations(d automation.Deps, data, appHome string, p automationParts) (*automation.Runner, *automation.Memory, *automation.Flaky, *automation.Pilot) {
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
	p.pilot.Deps = d
	pilot := automation.NewPilot(p.pilot)
	runner = automation.NewRunner(d.Log,
		automation.Job{Name: "parent guard", Look: guard.Look},
		automation.Job{Name: "epic auto-close", Look: epics.Look},
		automation.Job{Name: "flaky re-run", Look: flaky.Look},
		automation.Job{Name: "write-back", Look: writeBack.Look},
		automation.Job{Name: "session summary", Look: note.Look},
		automation.Job{Name: "binds", Look: binds.Look},
		automation.Job{Name: "clean up", Look: sweep.Look},
		automation.Job{Name: "autopilot", Look: pilot.Look})
	return runner, d.Memory, flaky, pilot
}

// accountAgents gives the agents that use an account: the agents of its defined account, else the agents with no
// account on its harness, which use the login of the machine. catalog has the added agents.
func accountAgents(defined []wire.AgentAccountView, catalog []wire.AgentView) func(wire.AgentAccount) []string {
	return func(a wire.AgentAccount) []string {
		i := slices.IndexFunc(defined, func(v wire.AgentAccountView) bool { return v.Def.ID == a.Defined })
		if i < 0 {
			i = slices.IndexFunc(defined, func(v wire.AgentAccountView) bool { return slices.Contains(v.Observed, a.ID) })
		}
		if i >= 0 {
			return defined[i].Agents
		}
		var out []string
		added := false // an added agent has the name of the harness
		for _, v := range catalog {
			added = added || v.Def.Name == a.Harness
			if v.Def.Account == "" && v.Def.CLI == a.Harness {
				out = append(out, v.Def.Name)
			}
		}
		if !added {
			out = append(out, a.Harness)
		}
		return out
	}
}

// autopilotStart starts the Plan or the Ship runbook of the project of an item, with the origin autopilot.
func autopilotStart(board *work.Board, books *runbook.Definitions, starter *runbook.Starter) func(context.Context, string, queue.Step) (wire.RunbookRun, error) {
	return func(ctx context.Context, key string, step queue.Step) (wire.RunbookRun, error) {
		it, err := board.Item(key)
		if err != nil {
			return wire.RunbookRun{}, err
		}
		project := it.Project.Summary.Identifier
		of := books.Ship
		if step == queue.StepPlan {
			of = books.Plan
		}
		b, ok := of(project)
		if !ok {
			return wire.RunbookRun{}, fmt.Errorf("%s has no %s runbook, or no loaded item %s.", project, step, key)
		}
		who := server.Who{Type: wire.ActorSystem, Name: "autopilot", Via: "daemon"}
		return starter.Start(ctx, who, key, runbook.RunAsk{Runbook: b.ID, Origin: wire.RunOriginAutopilot})
	}
}
