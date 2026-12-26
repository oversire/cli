package capture

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

// VerifyRows writes the verify.run.ended row when a run ends (verify.Broker).
type VerifyRows struct{ w *Writer }

func NewVerifyRows(w *Writer) *VerifyRows { return &VerifyRows{w: w} }

// OnEnd writes one row for an ended run. A cancelled run gives no row.
// The row has the tool, never the command line or the output.
func (r *VerifyRows) OnEnd(ctx context.Context, run wire.VerifyRun, s wire.DaemonSession) {
	if run.State == wire.VerifyCancelled {
		return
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
	d := wire.EventDraft{
		ID: session.ID("verify", run.ID, "ended"), Kind: wire.KindVerifyRunEnded, Via: "verify",
		Item: run.Item, Repo: run.Repo, Machine: run.Machine, ActorType: wire.ActorHuman,
		Summary: fmt.Sprintf("Verify %s: %s in %s on %s", verb(run.State), run.Tool, duration(run.DurationMs), run.Machine),
		Payload: payload(pl),
	}
	if run.EndedAt != nil {
		d.At = *run.EndedAt
	}
	if s.ID != "" {
		d.ActorType = wire.ActorAgent
	}
	r.w.AddFor(ctx, s, d)
}

// OnStalled writes one verify.run.stalled row for each stall of a running run (verify.StallRows).
// The row has the tool and the idle time, never the command line or the output.
func (r *VerifyRows) OnStalled(ctx context.Context, run wire.VerifyRun, s wire.DaemonSession, episode int, idle time.Duration) {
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
	r.w.AddFor(ctx, s, wire.EventDraft{
		ID: session.ID("verify", run.ID, "stalled", strconv.Itoa(episode)), At: at, Kind: wire.KindVerifyRunStalled, Via: "verify",
		Item: run.Item, Repo: run.Repo, Machine: run.Machine, ActorType: wire.ActorSystem, Actor: "verify",
		Summary: summary, Payload: payload(pl),
	})
}

// OnToolInstalled writes the verify.toolchain.installed row when a machine installs a pinned tool for a run (verify.ToolRows).
// The row has the tool, never the command line.
func (r *VerifyRows) OnToolInstalled(ctx context.Context, run wire.VerifyRun, machine string, tool wire.VerifyToolchain, took time.Duration) {
	version, _, _ := strings.Cut(tool.Version, " ")
	pl := map[string]any{"run": run.ID, "repo": run.Repo, "tool": tool.Name, "version": version, "source": tool.Source,
		"machine": machine, "durationMs": max(took.Milliseconds(), 0)}
	if run.Requester != "" {
		pl["requester"] = run.Requester
	}
	r.w.Add(ctx, wire.EventDraft{
		ID: session.ID("verify", run.ID, tool.Name, "installed"), Kind: wire.KindVerifyToolchainInstalled, Via: "verify",
		Item: run.Item, Repo: run.Repo, Machine: machine, ActorType: wire.ActorSystem, Actor: "verify",
		Summary: fmt.Sprintf("Installed %s %s (%s) on %s in %s", tool.Name, version, tool.Source, machine, duration(took.Milliseconds())),
		Payload: payload(pl),
	})
}

// OnDepsInstalled writes the verify.deps.installed row when a machine installs the project packages, or runs the prepare command, for a run (verify.DepsRows).
// The row has the manager, never the command line.
func (r *VerifyRows) OnDepsInstalled(ctx context.Context, run wire.VerifyRun, machine, repo, path, manager, lockfile string, took time.Duration) {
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
	r.w.Add(ctx, wire.EventDraft{
		ID: session.ID("verify", run.ID, repo, path, manager, "deps"), Kind: wire.KindVerifyDepsInstalled, Via: "verify",
		Item: run.Item, Repo: repo, Machine: machine, ActorType: wire.ActorSystem, Actor: "verify",
		Summary: summary, Payload: payload(pl),
	})
}

func verb(s wire.VerifyRunState) string {
	if s == wire.VerifyTimedOut {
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

// OnStatus writes the verify.status.posted row (verify.Attestor). The row has no command line.
func (r *VerifyRows) OnStatus(ctx context.Context, s wire.VerifyStatus) {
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
	r.w.Add(ctx, wire.EventDraft{
		ID: session.ID("verify", s.SHA, s.Job, "status"), At: s.At, Kind: wire.KindVerifyStatusPosted, Via: "verify",
		Repo: s.Repo, Machine: s.Machine, ActorType: wire.ActorSystem,
		Summary: fmt.Sprintf("Posted oversire/verify/%s on %s", s.Job, s.SHA[:min(len(s.SHA), 7)]),
		Payload: payload(pl),
	})
}
