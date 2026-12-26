package orca

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	vorca "github.com/trebi-ai/agent-visor/backend/orca"
)

// The pace of the shared Orca read. Each read starts two Orca CLI processes.
const (
	GateBusy    = 6 * time.Second  // between reads while an agent works
	GateIdle    = 30 * time.Second // between reads else
	GateHintGap = 6 * time.Second  // the least time from a read to a read that a hook of a known pane asks for
	GateMaxAge  = 45 * time.Second // a read older than this is not given to the readers
	// gateLimit is the --limit of the terminal list of the visor. A read with this many terminals can miss some.
	gateLimit = 500
)

// ErrNotDue is the error of a poll that the gate holds. The visor CLI turns it into text, so test for it only here.
var ErrNotDue = errors.New("orca: the poll is not due")

// State is one read of Orca: `worktree ps` and `terminal list`.
type State struct {
	Worktrees []vorca.Worktree
	Terminals []vorca.Terminal
	At        time.Time
	Busy      bool // an agent works
	Dirty     bool // a command changed Orca after this read
	rows      []worktree
}

// PollGate is the Runner of the Orca CLI of the visor backend. The backend polls each tick, and the gate starts
// the two processes of a poll only when a read is due. The driver, the watcher and the catalog use the last read.
type PollGate struct {
	inner vorca.Runner
	now   func() time.Time

	mu      sync.Mutex
	last    State
	have    bool
	pending []byte // the stdout of the worktree ps of the read that runs
	nextAt  time.Time
	due     bool
	hinted  bool
	panes   map[string]bool
	first   chan struct{}
}

func NewPollGate(inner vorca.Runner, now func() time.Time) *PollGate {
	return &PollGate{inner: inner, now: now, panes: map[string]bool{}, first: make(chan struct{})}
}

func (g *PollGate) Run(ctx context.Context, exe string, args []string) ([]byte, []byte, error) {
	switch {
	case command(args) == "worktree ps":
		g.mu.Lock()
		if !g.dueLocked() {
			g.mu.Unlock()
			return nil, nil, ErrNotDue
		}
		g.mu.Unlock()
		stdout, stderr, err := g.inner.Run(ctx, exe, args)
		g.mu.Lock()
		if err != nil {
			g.failLocked()
		} else {
			g.pending = stdout
		}
		g.mu.Unlock()
		return stdout, stderr, err
	case command(args) == "terminal list" && !slices.Contains(args, "--worktree"):
		stdout, stderr, err := g.inner.Run(ctx, exe, args)
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.pending == nil {
			return stdout, stderr, err
		}
		wts := g.pending
		g.pending = nil
		if err != nil || g.publishLocked(wts, stdout) != nil {
			g.failLocked()
		}
		return stdout, stderr, err
	}
	stdout, stderr, err := g.inner.Run(ctx, exe, args)
	if writes(args) {
		g.Touch()
	}
	return stdout, stderr, err
}

// HintPane tells that a hook of pane came. A pane that the last read does not have makes a read due at once.
func (g *PollGate) HintPane(pane string) {
	if g == nil || pane == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.panes[pane] {
		g.hinted = true
	} else {
		g.due = true
	}
}

// Touch tells that a command changed Orca. The next tick reads.
func (g *PollGate) Touch() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.due, g.last.Dirty = true, true
}

// Last gives the last read. ok is false when there is none or it is older than GateMaxAge.
func (g *PollGate) Last() (State, bool) {
	if g == nil {
		return State{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.last, g.have && g.now().Sub(g.last.At) <= GateMaxAge
}

// First waits for the first read.
func (g *PollGate) First(ctx context.Context) (State, error) {
	select {
	case <-g.first:
	case <-ctx.Done():
		return State{}, ctx.Err()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.last, nil
}

func (g *PollGate) dueLocked() bool {
	now := g.now()
	return !g.have || g.due || !now.Before(g.nextAt) || (g.hinted && now.Sub(g.last.At) >= GateHintGap)
}

// failLocked keeps the last read and tries again after GateIdle.
func (g *PollGate) failLocked() {
	g.pending = nil
	g.nextAt, g.due, g.hinted = g.now().Add(GateIdle), false, false
}

func (g *PollGate) publishLocked(wtsOut, termsOut []byte) error {
	var ps struct {
		Worktrees []vorca.Worktree `json:"worktrees"`
	}
	var rows struct {
		Worktrees []worktree `json:"worktrees"`
	}
	var list struct {
		Terminals []vorca.Terminal `json:"terminals"`
	}
	if err := result(wtsOut, &ps); err != nil {
		return err
	}
	if err := result(wtsOut, &rows); err != nil {
		return err
	}
	if err := result(termsOut, &list); err != nil {
		return err
	}
	s := State{Worktrees: ps.Worktrees, Terminals: list.Terminals, At: g.now(), rows: rows.Worktrees}
	panes := map[string]bool{}
	for _, w := range ps.Worktrees {
		for _, a := range w.Agents {
			panes[a.PaneKey] = true
			s.Busy = s.Busy || a.Effective().State == vorca.AgentWorking
		}
	}
	wait := GateIdle
	if s.Busy {
		wait = GateBusy
	}
	if !g.have {
		close(g.first)
	}
	g.last, g.have, g.panes = s, true, panes
	g.nextAt, g.due, g.hinted = s.At.Add(wait), false, false
	return nil
}

// result decodes the result object of a CLI reply.
func result(stdout []byte, v any) error {
	var reply struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(stdout, &reply); err != nil {
		return err
	}
	if !reply.OK {
		return fmt.Errorf("orca: the reply is not ok")
	}
	return json.Unmarshal(reply.Result, v)
}

// command gives the first two words of an Orca CLI call.
func command(args []string) string {
	if len(args) < 2 {
		return ""
	}
	return args[0] + " " + args[1]
}

// writes tells if an Orca CLI call changes the workspaces or the terminals.
func writes(args []string) bool {
	switch command(args) {
	case "terminal create", "terminal split", "terminal set-pane-title", "terminal send", "terminal close", "terminal switch", "worktree create", "worktree rm":
		return true
	}
	return false
}
