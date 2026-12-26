package verify

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/session"
)

const (
	defaultStallAfter = 5 * time.Minute
	stallEvery        = time.Minute
)

// TreeCPU holds the CPU time (user + system) of each process of one tree, by pid.
type TreeCPU map[int]time.Duration

// movedFrom tells if a process is new or used more CPU time than in old.
// A process that is gone is no move: the sum can drop when a child ends.
func (t TreeCPU) movedFrom(old TreeCPU) bool {
	for pid, cpu := range t {
		if was, ok := old[pid]; !ok || cpu > was {
			return true
		}
	}
	return false
}

// CPUSampler gives the process tree of each root: the root, the processes whose parent chain goes to the root,
// and the processes in the process group of the root. A root that is gone gives no entry.
type CPUSampler interface {
	Sample(ctx context.Context, roots []int) (map[int]TreeCPU, error)
}

var errNoSampler = errors.New("This system has no CPU sampler.") //nolint:staticcheck // a person reads the text

// screenLock is the lock state of the screen of this machine. Only macOS knows it.
type screenLock int

const (
	lockUnknown screenLock = iota
	lockOff
	lockOn
)

func (s screenLock) hint(after time.Duration, machine string) string {
	base := fmt.Sprintf("No output and no CPU for %s.", limitText(after))
	switch s {
	case lockOn:
		return base + " The screen is locked. A macOS prompt can block this run. Unlock the Mac and look for a prompt."
	case lockOff:
		return base + " A macOS prompt can block this run. Look for a prompt on " + machine + "."
	}
	return base
}

var (
	screenLockedKey = regexp.MustCompile(`<key>CGSSessionScreenIsLocked</key>\s*<true/>`)
	consoleUsersKey = regexp.MustCompile(`<key>IOConsoleUsers</key>`)
)

// screenLockIn reads the lock state from the plist of `ioreg -n Root -d1 -a`.
func screenLockIn(plist []byte) screenLock {
	switch {
	case screenLockedKey.Match(plist):
		return lockOn
	case consoleUsersKey.Match(plist):
		return lockOff
	}
	return lockUnknown
}

// stallWatch is the stall state of the command of one run. The broker mutex guards it.
type stallWatch struct {
	pid      int // 0: the command does not run
	cpu      TreeCPU
	movedAt  time.Time // the last output or CPU time
	episodes int
}

// watch starts the watch of a new process, or stops it with pid 0.
func (w *stallWatch) watch(pid int, now time.Time) {
	w.pid, w.cpu = pid, nil
	if pid > 0 {
		w.movedAt = now
	}
}

func (w *stallWatch) wrote(now time.Time) { w.movedAt = now }

// sampled keeps a new sample. The first sample is only the base, so the idle time counts from the start.
func (w *stallWatch) sampled(cpu TreeCPU, now time.Time) {
	if w.cpu != nil && cpu.movedFrom(w.cpu) {
		w.movedAt = now
	}
	w.cpu = cpu
}

func (w *stallWatch) idle(now time.Time) time.Duration { return now.Sub(w.movedAt) }

// StallRows writes the verify.run.stalled row. The broker finds it with a type check on rows, as it does for ToolRows.
type StallRows interface {
	OnStalled(ctx context.Context, run checks.VerifyRun, s session.DaemonSession, episode int, idle time.Duration)
}

// watched gives the running runs that have a command, and the process of each command.
func (b *Broker) watched() (runs []*liveRun, pids []int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, l := range b.live {
		if l.run.State == checks.VerifyRunning && l.watch.pid > 0 {
			runs, pids = append(runs, l), append(pids, l.watch.pid)
		}
	}
	return runs, pids
}

// watchStalls samples the CPU time of each running command one time, then marks or clears the stall of each run.
// It does not stop a run.
func (b *Broker) watchStalls(ctx context.Context) {
	runs, pids := b.watched()
	if len(runs) == 0 {
		return
	}
	trees, err := b.cpu.Sample(ctx, pids)
	if err != nil {
		if !errors.Is(err, errNoSampler) {
			b.log.DebugContext(ctx, "verify: cannot sample the CPU time", "err", err)
		}
		return
	}
	now := b.clock()
	var stalled, cleared []*liveRun
	since := map[*liveRun]time.Time{}
	b.mu.Lock()
	for i, l := range runs {
		tree, ok := trees[pids[i]]
		if !ok || l.watch.pid != pids[i] || l.run.State != checks.VerifyRunning {
			continue
		}
		l.watch.sampled(tree, now)
		switch {
		case l.watch.idle(now) >= b.o.StallAfter:
			stalled = append(stalled, l)
			since[l] = l.watch.movedAt
		case l.run.Stall != nil:
			cleared = append(cleared, l)
		}
	}
	b.mu.Unlock()
	for _, l := range cleared {
		b.setStall(ctx, l, nil)
	}
	if len(stalled) == 0 {
		return
	}
	lock := b.screen(ctx)
	for _, l := range stalled {
		b.setStall(ctx, l, &checks.VerifyStall{Since: since[l].UTC(), Hint: lock.hint(b.o.StallAfter, b.o.Machine), ScreenLocked: lock == lockOn})
	}
}

// setStall sets the stall mark of a running run, or clears it with nil. A new mark starts an episode and writes a row.
// A mark that does not change does nothing.
func (b *Broker) setStall(ctx context.Context, l *liveRun, s *checks.VerifyStall) {
	ctx = obs.WithTrace(context.WithoutCancel(ctx), l.trace)
	b.mu.Lock()
	if l.ending || b.live[l.run.ID] != l || l.run.State != checks.VerifyRunning || l.run.Stall.Equal(s) {
		b.mu.Unlock()
		return
	}
	episode := 0
	if l.run.Stall == nil && s != nil {
		l.watch.episodes++
		episode = l.watch.episodes
	}
	l.run.Stall = s
	run := l.run
	// Under the lock, so that the end record of finish comes after this record.
	err := b.ledger.Update(ctx, run)
	b.mu.Unlock()
	if err != nil {
		b.log.WarnContext(ctx, "verify: cannot write the run", "run", run.ID, "err", err)
	}
	b.publish(ctx, run)
	b.poke(l)
	if rows, ok := b.rows.(StallRows); ok && episode > 0 {
		rows.OnStalled(ctx, run, b.session(l), episode, b.clock().Sub(s.Since))
	}
}

// watchPID starts the stall watch of the command of a run, or stops it with pid 0.
func (b *Broker) watchPID(l *liveRun, pid int) {
	b.mu.Lock()
	l.watch.watch(pid, b.clock())
	b.mu.Unlock()
}

// wrote wakes the readers of the log and counts the output as a move of the command.
func (b *Broker) wrote(l *liveRun) {
	b.mu.Lock()
	close(l.changed)
	l.changed = make(chan struct{})
	l.watch.wrote(b.clock())
	b.mu.Unlock()
}
