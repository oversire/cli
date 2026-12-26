package vendors_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

var limits = vendors.Limits{
	PerMinute: 60, Concurrent: 2, Reserved: 1, MaxWait: time.Minute,
	FirstBlock: 15 * time.Second, MaxBlock: time.Minute, Quiet: 10 * time.Minute,
}

func gate(o vendors.GatesOptions, edit ...func(*vendors.Limits)) *vendors.Gate {
	l := limits
	for _, f := range edit {
		f(&l)
	}
	return vendors.NewGates(o).Get("plane:acme", l)
}

// pass enters and leaves, and gives the time of the wait.
func pass(t *testing.T, ctx context.Context, g *vendors.Gate) time.Duration { //nolint:revive // t comes first in a test helper
	t.Helper()
	start := time.Now()
	leave, err := g.Enter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	leave()
	return time.Since(start)
}

// park starts a call that waits, and gives its result channel.
func park(ctx context.Context, g *vendors.Gate, done func()) <-chan error {
	out := make(chan error, 1)
	go func() {
		leave, err := g.Enter(ctx)
		if err == nil {
			if done != nil {
				done()
			}
			leave()
		}
		out <- err
	}()
	synctest.Wait()
	return out
}

func wantLimited(t *testing.T, err error, after time.Duration) {
	t.Helper()
	var e *vendors.Error
	if !errors.Is(err, vendors.ErrRateLimited) || !errors.As(err, &e) || e.RetryAfter != after {
		t.Errorf("want ErrRateLimited after %v, got %v %+v", after, err, e)
	}
}

func TestGate(t *testing.T) {
	bg := context.Background()
	user := vendors.WithUser(bg)
	for name, run := range map[string]func(t *testing.T){
		"burst and calls each minute": func(t *testing.T) {
			g := gate(vendors.GatesOptions{}, func(l *vendors.Limits) { l.PerMinute, l.Burst = 6, 2 })
			for i, want := range []time.Duration{0, 0, 10 * time.Second, 10 * time.Second} {
				if got := pass(t, bg, g); got != want {
					t.Errorf("call %d waits %v", i, got)
				}
			}
		},
		"user before background": func(t *testing.T) {
			g := gate(vendors.GatesOptions{}, func(l *vendors.Limits) { l.Concurrent, l.Reserved = 1, 0 })
			leave, _ := g.Enter(bg)
			var order []string
			park(bg, g, func() { order = append(order, "background") })
			park(user, g, func() { order = append(order, "user") })
			leave()
			synctest.Wait()
			if !slices.Equal(order, []string{"user", "background"}) {
				t.Error(order)
			}
		},
		"user takes the next token": func(t *testing.T) {
			g := gate(vendors.GatesOptions{}, func(l *vendors.Limits) { l.Burst = 1 })
			pass(t, bg, g)
			start := time.Now()
			var background, person time.Duration
			park(bg, g, func() { background = time.Since(start) })
			park(user, g, func() { person = time.Since(start) })
			time.Sleep(time.Minute)
			synctest.Wait()
			if person != time.Second || background != 2*time.Second {
				t.Error(person, background)
			}
		},
		"reserved slot": func(t *testing.T) {
			g := gate(vendors.GatesOptions{})
			leave, _ := g.Enter(bg)
			second := park(bg, g, nil)
			if got := pass(t, user, g); got != 0 || len(second) != 0 {
				t.Error("user waits", got, "or the second background call did not wait")
			}
			leave()
			if err := <-second; err != nil {
				t.Error(err)
			}
		},
		"cancel of a parked call": func(t *testing.T) {
			g := gate(vendors.GatesOptions{}, func(l *vendors.Limits) { l.Concurrent, l.Reserved = 1, 0 })
			leave, _ := g.Enter(bg)
			ctx, cancel := context.WithCancel(user)
			parked := park(ctx, g, nil)
			other := park(bg, g, nil)
			cancel()
			if err := <-parked; !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			leave()
			if err := <-other; err != nil {
				t.Error(err)
			}
		},
		"vendor time and an empty bucket after it": func(t *testing.T) {
			g := gate(vendors.GatesOptions{})
			g.Block(vendors.BlockSecondary, 20*time.Second, time.Now().Add(time.Hour))
			// 21 s of block, then one token for each second.
			for _, want := range []time.Duration{22 * time.Second, time.Second} {
				if got := pass(t, bg, g); got != want {
					t.Error(got)
				}
			}
		},
		"empty quota": func(t *testing.T) {
			b := gate(vendors.GatesOptions{}).Block(vendors.BlockPrimary, 0, time.Now().Add(30*time.Second))
			if got := b.Until.Sub(b.Since); got != 31*time.Second || b.Kind != vendors.BlockPrimary {
				t.Error(got, b.Kind)
			}
		},
		"doubled wait, cap and strike reset": func(t *testing.T) {
			g := gate(vendors.GatesOptions{})
			for i, want := range []time.Duration{15, 30, 60, 60} {
				b := g.Block(vendors.BlockSecondary, 0, time.Time{})
				if got := b.Until.Sub(b.Since); got != want*time.Second || b.Strikes != i+1 {
					t.Error(got, b.Strikes)
				}
				time.Sleep(time.Until(b.Until))
			}
			time.Sleep(limits.Quiet)
			if b := g.Block(vendors.BlockSecondary, 0, time.Time{}); b.Strikes != 1 {
				t.Error("strikes after a quiet time:", b.Strikes)
			}
		},
		"longer block wins": func(t *testing.T) {
			var seen []string
			g := gate(vendors.GatesOptions{OnBlock: func(key string, b vendors.Block) {
				seen = append(seen, key+" "+b.Until.Sub(b.Since).String())
			}})
			for _, after := range []time.Duration{30, 5, 90} {
				g.Block(vendors.BlockSecondary, after*time.Second, time.Time{})
			}
			b, ok := g.Blocked()
			if !ok || b.Strikes != 1 || !slices.Equal(seen, []string{"plane:acme 31s", "plane:acme 1m31s"}) {
				t.Error(ok, b, seen)
			}
		},
		"MaxWait": func(t *testing.T) {
			g := gate(vendors.GatesOptions{})
			g.Block(vendors.BlockSecondary, 90*time.Second, time.Time{})
			_, err := g.Enter(user)
			wantLimited(t, err, 91*time.Second)
			time.Sleep(31 * time.Second)
			if got := pass(t, bg, g); got != time.Minute+time.Second {
				t.Error(got)
			}
			none := gate(vendors.GatesOptions{}, func(l *vendors.Limits) { l.MaxWait = 0 })
			none.Block(vendors.BlockSecondary, time.Second, time.Time{})
			_, err = none.Enter(bg)
			wantLimited(t, err, 2*time.Second)
		},
		"a parked call fails when a block starts": func(t *testing.T) {
			g := gate(vendors.GatesOptions{})
			leave, _ := g.Enter(bg)
			defer leave()
			parked := park(bg, g, nil)
			g.Block(vendors.BlockSecondary, time.Hour, time.Time{})
			wantLimited(t, <-parked, time.Hour+time.Second)
		},
		"old budget and a budget out of order": func(t *testing.T) {
			gates := vendors.NewGates(vendors.GatesOptions{})
			g := gates.Get("github:b", limits)
			gates.Get("github:a", limits).Block(vendors.BlockPrimary, time.Hour, time.Time{})
			now := time.Now()
			for _, b := range []vendors.Budget{
				{Remaining: 9, ResetAt: now},
				{Remaining: 500, ResetAt: now.Add(time.Hour)}, // a new window
				{Remaining: 1, ResetAt: now},                  // an old window
				{Remaining: 400, ResetAt: now.Add(time.Hour)},
				{Remaining: 450, ResetAt: now.Add(time.Hour)}, // out of order
			} {
				g.Record("core", b)
			}
			s := gates.Status()
			if len(s) != 2 || s[0].Key != "github:a" || s[0].Block == nil || s[1].Block != nil || s[1].Budgets["core"].Remaining != 400 {
				t.Errorf("%+v", s)
			}
		},
		"a block after a restart, and an expired file": func(t *testing.T) {
			o := vendors.GatesOptions{Dir: filepath.Join(t.TempDir(), "gates")}
			want := gate(o).Block(vendors.BlockSecondary, 30*time.Second, time.Time{})
			files, _ := filepath.Glob(filepath.Join(o.Dir, "*.json"))
			if len(files) != 1 || strings.Contains(files[0], "acme") {
				t.Fatal(files)
			}
			if info, err := os.Stat(files[0]); runtime.GOOS != "windows" && (err != nil || info.Mode().Perm() != 0o600) {
				t.Error(info.Mode(), err)
			}
			g := gate(o)
			if b, ok := g.Blocked(); !ok || !b.Until.Equal(want.Until) || b.Strikes != 1 {
				t.Error(ok, b)
			}
			time.Sleep(time.Hour)
			g = gate(o)
			if _, ok := g.Blocked(); ok || pass(t, bg, g) != 0 {
				t.Error("an expired block stops calls")
			}
			if b := g.Block(vendors.BlockSecondary, 0, time.Time{}); b.Strikes != 1 {
				t.Error(b.Strikes)
			}
		},
	} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, run) })
	}
}
