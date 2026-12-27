package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// Events writes the event rows (session.Writer).
type Events interface {
	Add(ctx context.Context, d event.Draft)
	AddFor(ctx context.Context, s session.DaemonSession, d event.Draft)
	Complete(ctx context.Context, s session.DaemonSession, d event.Draft) (event.Draft, bool)
}

// Rows writes the event rows of Verify. It is the RunRows, ToolRows, DepsRows, StallRows and StatusRows of the module.
type Rows struct{ events Events }

func NewRows(events Events) *Rows { return &Rows{events: events} }

// EndRow gives the row of an ended run. A cancelled run gives no row.
// The row has the tool, never the command line or the output.
func (r *Rows) EndRow(ctx context.Context, run checks.VerifyRun, s session.DaemonSession) (event.Draft, bool) {
	if run.State == checks.VerifyCancelled {
		return event.Draft{}, false
	}
	pl := map[string]any{"run": run.ID, "repo": run.Repo, "tool": run.Tool, "state": string(run.State),
		"machine": run.Machine, "durationMs": max(run.DurationMs, 0), "full": run.Full, "clean": run.Clean}
	if k := run.Key; k != "" {
		pl["key"] = k[:min(len(k), 12)]
	}
	if run.Exit != nil {
		pl["exit"] = *run.Exit
	}
	if run.Requester != "" {
		pl["requester"] = run.Requester
	}
	if n := len(run.FailedTests); n > 0 {
		pl["failed"] = n
	}
	if a := run.Answers; a != nil {
		pl["shared"], pl["cached"] = a.Shared, a.Cached
	}
	if st := run.StartedAt; st != nil && !run.QueuedAt.IsZero() && !st.Before(run.QueuedAt) {
		pl["waitMs"] = st.Sub(run.QueuedAt).Milliseconds()
	}
	if run.Path != "" {
		pl["path"] = run.Path
	}
	d := event.Draft{
		ID: session.ID("verify", run.ID, "ended"), Kind: checks.KindVerifyRunEnded, Via: "verify",
		Item: run.Item, Repo: run.Repo, Machine: run.Machine, ActorType: event.ActorHuman,
		Summary: fmt.Sprintf("Verify %s: %s in %s on %s", verb(run.State), run.Tool, duration(run.DurationMs), run.Machine),
		Payload: payload(pl),
	}
	if run.EndedAt != nil {
		d.At = *run.EndedAt
	}
	if s.ID != "" {
		d.ActorType = event.ActorAgent
	}
	return r.events.Complete(ctx, s, d)
}

// OnStalled writes one verify.run.stalled row for each stall of a running run.
// The row has the tool and the idle time, never the command line or the output.
func (r *Rows) OnStalled(ctx context.Context, run checks.VerifyRun, s session.DaemonSession, episode int, idle time.Duration) {
	pl := map[string]any{"run": run.ID, "repo": run.Repo, "tool": run.Tool, "machine": run.Machine,
		"idleMs": max(idle.Milliseconds(), 0), "episode": episode}
	if run.Requester != "" {
		pl["requester"] = run.Requester
	}
	if run.Path != "" {
		pl["path"] = run.Path
	}
	summary := fmt.Sprintf("Verify stalled: %s on %s for %s", run.Tool, run.Machine, duration(idle.Milliseconds()))
	var at time.Time
	if st := run.Stall; st != nil {
		at = st.Since.Add(idle)
		if st.ScreenLocked {
			pl["screenLocked"] = true
			summary += ", the screen is locked"
		}
	}
	r.events.AddFor(ctx, s, event.Draft{
		ID: session.ID("verify", run.ID, "stalled", strconv.Itoa(episode)), At: at, Kind: checks.KindVerifyRunStalled, Via: "verify",
		Item: run.Item, Repo: run.Repo, Machine: run.Machine, ActorType: event.ActorSystem, Actor: "verify",
		Summary: summary, Payload: payload(pl),
	})
}

// OnToolInstalled writes the verify.toolchain.installed row when a machine installs a pinned tool for a run.
// The row has the tool, never the command line.
func (r *Rows) OnToolInstalled(ctx context.Context, run checks.VerifyRun, machine string, tool checks.VerifyToolchain, took time.Duration) {
	version, _, _ := strings.Cut(tool.Version, " ")
	pl := map[string]any{"run": run.ID, "repo": run.Repo, "tool": tool.Name, "version": version, "source": tool.Source,
		"machine": machine, "durationMs": max(took.Milliseconds(), 0)}
	if run.Requester != "" {
		pl["requester"] = run.Requester
	}
	r.events.Add(ctx, event.Draft{
		ID: session.ID("verify", run.ID, tool.Name, "installed"), Kind: checks.KindVerifyToolchainInstalled, Via: "verify",
		Item: run.Item, Repo: run.Repo, Machine: machine, ActorType: event.ActorSystem, Actor: "verify",
		Summary: fmt.Sprintf("Installed %s %s (%s) on %s in %s", tool.Name, version, tool.Source, machine, duration(took.Milliseconds())),
		Payload: payload(pl),
	})
}

// OnDepsInstalled writes the verify.deps.installed row when a machine installs the project packages, or runs the prepare command, for a run.
// The row has the manager, never the command line.
func (r *Rows) OnDepsInstalled(ctx context.Context, run checks.VerifyRun, machine, repo, path, manager, lockfile string, took time.Duration) {
	pl := map[string]any{"run": run.ID, "repo": repo, "manager": manager, "lockfile": lockfile, "machine": machine, "durationMs": max(took.Milliseconds(), 0)}
	if path != "" {
		pl["path"] = path
	}
	if run.Requester != "" {
		pl["requester"] = run.Requester
	}
	summary := fmt.Sprintf("Installed the %s packages of %s on %s in %s", manager, repo, machine, duration(took.Milliseconds()))
	if manager == "prepare" {
		summary = fmt.Sprintf("Ran the prepare command of %s on %s in %s", repo, machine, duration(took.Milliseconds()))
	}
	r.events.Add(ctx, event.Draft{
		ID: session.ID("verify", run.ID, repo, path, manager, "deps"), Kind: checks.KindVerifyDepsInstalled, Via: "verify",
		Item: run.Item, Repo: repo, Machine: machine, ActorType: event.ActorSystem, Actor: "verify",
		Summary: summary, Payload: payload(pl),
	})
}

// payload gives the JSON payload of a row.
func payload(m map[string]any) json.RawMessage {
	b, _ := json.Marshal(m)
	return b
}

func verb(s checks.VerifyRunState) string {
	if s == checks.VerifyTimedOut {
		return "timed out"
	}
	return string(s)
}

func duration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Second:
		return "under 1s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
}

// OnStatus writes the verify.status.posted row. The row has no command line.
func (r *Rows) OnStatus(ctx context.Context, s checks.VerifyStatus) {
	pl := map[string]any{"repo": s.Repo, "sha": s.SHA, "job": s.Job, "run": s.Run}
	if s.Tree != "" {
		pl["tree"] = s.Tree
	}
	if s.Machine != "" {
		pl["machine"] = s.Machine
	}
	if s.State != "" {
		pl["state"] = s.State
	}
	r.events.Add(ctx, event.Draft{
		ID: session.ID("verify", s.SHA, s.Job, "status"), At: s.At, Kind: checks.KindVerifyStatusPosted, Via: "verify",
		Repo: s.Repo, Machine: s.Machine, ActorType: event.ActorSystem,
		Summary: fmt.Sprintf("Posted oversire/verify/%s on %s", s.Job, s.SHA[:min(len(s.SHA), 7)]),
		Payload: payload(pl),
	})
}
