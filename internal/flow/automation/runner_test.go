package automation_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/automation"
)

// testRow is a row of one kind with an empty payload.
type testRow struct{ kind string }

func (r testRow) Kind() string { return r.kind }

// wakeRig runs a Runner with one job and its Module on a real event log.
type wakeRig struct {
	t      *testing.T
	add    func(kind, machine string, age time.Duration)
	looks  chan struct{}  // one value for each look that starts
	gate   chan struct{}  // a look ends when it gets a value or the gate is closed
	seen   chan event.Row // the rows that the consumer handled
	core   *store.DB
	start  func() (stop func())
	onLook func() // runs in each look
}

func newWakeRig(t *testing.T) *wakeRig {
	core, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { core.Close() })
	log, err := event.New(t.Context(), core)
	if err != nil {
		t.Fatal(err)
	}
	rig := &wakeRig{t: t, core: core, looks: make(chan struct{}, 1000), seen: make(chan event.Row, 1000), gate: make(chan struct{}),
		onLook: func() {}}
	close(rig.gate)
	rig.add = func(kind, machine string, age time.Duration) {
		err := core.Tx(t.Context(), func(tx *store.Tx) error {
			return event.Emit(tx, testRow{kind}, event.Subject{Machine: machine, At: time.Now().Add(-age)})
		})
		if err != nil {
			t.Error(err)
		}
	}
	rig.start = func() func() {
		gate := rig.gate
		r := automation.NewRunner(slog.New(slog.DiscardHandler), automation.Job{Name: "job", Every: time.Hour,
			Look: func(ctx context.Context) error {
				rig.looks <- struct{}{}
				rig.onLook()
				select {
				case <-gate:
				case <-ctx.Done():
				}
				return nil
			}})
		module := r.Module("mbp")
		handle := module.React[0].Handle
		module.React[0].Handle = func(ctx context.Context, tx *store.Tx, row event.Row) error {
			err := handle(ctx, tx, row)
			rig.seen <- row
			return err
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 2)
		go func() { done <- app.Run(ctx, core, log, module) }()
		waitCursor(t, core, 0) // a new consumer starts at the head
		go func() { done <- r.Run(ctx) }()
		return func() {
			cancel()
			for range 2 {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
		}
	}
	return rig
}

// waitCursor returns when the cursor of the consumer is at seq or after it.
func waitCursor(t *testing.T, core *store.DB, seq int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		var n int
		err := core.Read(t.Context()).QueryRowContext(t.Context(),
			"SELECT COUNT(*) FROM event_cursors WHERE name = 'flow.automation' AND seq >= ?", seq).Scan(&n)
		if err != nil || time.Now().After(deadline) {
			t.Fatal("no cursor of the consumer", err)
		}
		if n == 1 {
			return
		}
	}
}

func (rig *wakeRig) look() {
	rig.t.Helper()
	select {
	case <-rig.looks:
	case <-time.After(10 * time.Second):
		rig.t.Fatal("no look")
	}
}

// handled waits until the consumer handled n rows, and gives the last one.
func (rig *wakeRig) handled(n int) (row event.Row) {
	rig.t.Helper()
	for range n {
		select {
		case row = <-rig.seen:
		case <-time.After(10 * time.Second):
			rig.t.Fatal("the consumer did not handle the rows")
		}
	}
	return row
}

// passed returns when the consumer is past all rows: it adds a row that wakes no job, and waits for it.
func (rig *wakeRig) passed() {
	rig.t.Helper()
	rig.add("review.viewed", "mbp", 0)
	for rig.handled(1).Kind != "review.viewed" {
	}
}

func (rig *wakeRig) noLook() {
	rig.t.Helper()
	select {
	case <-rig.looks:
		rig.t.Fatal("a look with no reason")
	case <-time.After(200 * time.Millisecond):
	}
}

// The rows of the event log wake the jobs.
func TestModuleWakes(t *testing.T) {
	const old = 11 * time.Minute
	for _, c := range []struct {
		name, kind, machine string
		age                 time.Duration
		wakes               bool
	}{
		{"settings", "settings.changed", "mbp", 0, true},
		{"project settings", "project.settings_changed", "mbp", 0, true},
		{"settings of a member", "settings.changed", "mini", 0, true},
		{"review of a member", "review.submitted", "mini", 0, true},
		{"run of a member", "runbook.step_ended", "mini", 0, true},
		{"own review: the engine calls Wake", "review.submitted", "mbp", 0, false},
		{"own run: the engine calls Wake", "runbook.step_started", "mbp", 0, false},
		{"other kind", "git.merge", "mini", 0, false},
		{"old row", "settings.changed", "mbp", old, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newWakeRig(t)
			defer rig.start()()
			rig.look()
			rig.add(c.kind, c.machine, c.age)
			if c.wakes {
				rig.look()
			} else {
				rig.passed()
			}
			rig.noLook()
		})
	}
}

// Many rows during one look give one more look.
func TestModuleBurst(t *testing.T) {
	rig := newWakeRig(t)
	gate := make(chan struct{})
	rig.gate = gate
	defer rig.start()()
	rig.look()
	for range 50 {
		rig.add("settings.changed", "mbp", 0)
	}
	rig.handled(50)
	close(gate)
	rig.look()
	rig.noLook()
}

// The rows that the jobs write do not wake the jobs again.
func TestModuleNoCircle(t *testing.T) {
	rig := newWakeRig(t)
	rig.onLook = func() {
		for _, kind := range []string{"queue.autopilot_item_started", "pace.held", "queue.held", "item.status_changed",
			"git.merge", "item.shipped", "plan.started", "runbook.step_started"} {
			rig.add(kind, "mbp", 0)
		}
	}
	defer rig.start()()
	rig.look()
	rig.handled(1) // runbook.step_started is the only kind of the consumer
	rig.noLook()
}

// A restart does not give a handled row to the jobs again. A row from the time of the stop wakes them.
func TestModuleRestart(t *testing.T) {
	rig := newWakeRig(t)
	stop := rig.start()
	rig.look()
	rig.add("settings.changed", "mbp", 0)
	rig.handled(1)
	rig.look()
	waitCursor(t, rig.core, 1) // the row is done only after its commit
	stop()

	rig.add("review.ready", "mini", 0)
	defer rig.start()()
	rig.handled(1)
	rig.look() // the look at the start
	select {
	case row := <-rig.seen:
		t.Fatal("the consumer handled a row again: ", row.Kind)
	case <-time.After(200 * time.Millisecond):
	}
}

// logLines counts the log lines that hold a text.
type logLines struct {
	mu  sync.Mutex
	all []string
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.all = append(l.all, string(p))
	return len(p), nil
}

func (l *logLines) with(text string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(l.all), func(s string) bool { return !strings.Contains(s, text) }))
}

func TestRunner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		looks := map[string]int{}
		look := func(name string) {
			mu.Lock()
			defer mu.Unlock()
			looks[name]++
		}
		check := func(step string, fast, slow int) {
			t.Helper()
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			if fast >= 0 && looks["fast"] != fast || looks["slow"] != slow {
				t.Errorf("%s: fast %d, slow %d", step, looks["fast"], looks["slow"])
			}
		}
		release, lines := make(chan struct{}), &logLines{}
		r := automation.NewRunner(slog.New(slog.NewTextHandler(lines, nil)),
			automation.Job{Name: "fast", Look: func(context.Context) error { look("fast"); return errors.New("boom") }},
			automation.Job{Name: "slow", Look: func(ctx context.Context) error {
				look("slow")
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil
			}})
		ctx, cancel := context.WithCancel(t.Context())
		done, start := make(chan error), time.Now()
		go func() { done <- r.Run(ctx) }()
		check("start", 1, 1)
		for range 10 {
			r.Wake()
		}
		release <- struct{}{}
		check("ten bells in one look", -1, 2)
		release <- struct{}{}
		check("no more", -1, 2)
		synctest.Wait()
		mu.Lock()
		before := looks["fast"]
		mu.Unlock()
		time.Sleep(3 * time.Minute) // the slow job is in its look
		check("each minute", before+3, 3)
		if n := lines.with("boom"); n != 1 {
			t.Errorf("log lines in the first hour: %d", n)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if n := lines.with("boom"); n != 2 {
			t.Errorf("log lines after an hour: %d", n)
		}
		cancel()
		if err := <-done; err != nil || !r.Since().Equal(start) {
			t.Errorf("run: %v, since %v", err, r.Since())
		}
	})
}
