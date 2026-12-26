package provider_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

var limits = provider.Limits{
	PerMinute: 60, Concurrent: 2, Reserved: 1, MaxWait: time.Minute,
	FirstBlock: 15 * time.Second, MaxBlock: time.Minute, Quiet: 10 * time.Minute,
}

func gate(o provider.GatesOptions, edit ...func(*provider.Limits)) *provider.Gate {
	l := limits
	for _, f := range edit {
		f(&l)
	}
	return provider.NewGates(o).Get("plane:acme", l)
}

// pass enters and leaves, and gives the time of the wait.
func pass(t *testing.T, ctx context.Context, g *provider.Gate) time.Duration {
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
func park(ctx context.Context, g *provider.Gate, done func()) <-chan error {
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
	var e *provider.Error
	if !errors.Is(err, provider.ErrRateLimited) || !errors.As(err, &e) || e.RetryAfter != after {
		t.Errorf("want ErrRateLimited after %v, got %v %+v", after, err, e)
	}
}

func TestGate(t *testing.T) {
	bg := context.Background()
	user := provider.WithUser(bg)
	for name, run := range map[string]func(t *testing.T){
		"burst and calls each minute": func(t *testing.T) {
			g := gate(provider.GatesOptions{}, func(l *provider.Limits) { l.PerMinute, l.Burst = 6, 2 })
			for i, want := range []time.Duration{0, 0, 10 * time.Second, 10 * time.Second} {
				if got := pass(t, bg, g); got != want {
					t.Errorf("call %d waits %v", i, got)
				}
			}
		},
		"user before background": func(t *testing.T) {
			g := gate(provider.GatesOptions{}, func(l *provider.Limits) { l.Concurrent, l.Reserved = 1, 0 })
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
			g := gate(provider.GatesOptions{}, func(l *provider.Limits) { l.Burst = 1 })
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
			g := gate(provider.GatesOptions{})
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
			g := gate(provider.GatesOptions{}, func(l *provider.Limits) { l.Concurrent, l.Reserved = 1, 0 })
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
			g := gate(provider.GatesOptions{})
			g.Block(provider.BlockSecondary, 20*time.Second, time.Now().Add(time.Hour))
			// 21 s of block, then one token for each second.
			for _, want := range []time.Duration{22 * time.Second, time.Second} {
				if got := pass(t, bg, g); got != want {
					t.Error(got)
				}
			}
		},
		"empty quota": func(t *testing.T) {
			b := gate(provider.GatesOptions{}).Block(provider.BlockPrimary, 0, time.Now().Add(30*time.Second))
			if got := b.Until.Sub(b.Since); got != 31*time.Second || b.Kind != provider.BlockPrimary {
				t.Error(got, b.Kind)
			}
		},
		"doubled wait, cap and strike reset": func(t *testing.T) {
			g := gate(provider.GatesOptions{})
			for i, want := range []time.Duration{15, 30, 60, 60} {
				b := g.Block(provider.BlockSecondary, 0, time.Time{})
				if got := b.Until.Sub(b.Since); got != want*time.Second || b.Strikes != i+1 {
					t.Error(got, b.Strikes)
				}
				time.Sleep(time.Until(b.Until))
			}
			time.Sleep(limits.Quiet)
			if b := g.Block(provider.BlockSecondary, 0, time.Time{}); b.Strikes != 1 {
				t.Error("strikes after a quiet time:", b.Strikes)
			}
		},
		"longer block wins": func(t *testing.T) {
			var seen []string
			g := gate(provider.GatesOptions{OnBlock: func(key string, b provider.Block) {
				seen = append(seen, key+" "+b.Until.Sub(b.Since).String())
			}})
			for _, after := range []time.Duration{30, 5, 90} {
				g.Block(provider.BlockSecondary, after*time.Second, time.Time{})
			}
			b, ok := g.Blocked()
			if !ok || b.Strikes != 1 || !slices.Equal(seen, []string{"plane:acme 31s", "plane:acme 1m31s"}) {
				t.Error(ok, b, seen)
			}
		},
		"MaxWait": func(t *testing.T) {
			g := gate(provider.GatesOptions{})
			g.Block(provider.BlockSecondary, 90*time.Second, time.Time{})
			_, err := g.Enter(user)
			wantLimited(t, err, 91*time.Second)
			time.Sleep(31 * time.Second)
			if got := pass(t, bg, g); got != time.Minute+time.Second {
				t.Error(got)
			}
			none := gate(provider.GatesOptions{}, func(l *provider.Limits) { l.MaxWait = 0 })
			none.Block(provider.BlockSecondary, time.Second, time.Time{})
			_, err = none.Enter(bg)
			wantLimited(t, err, 2*time.Second)
		},
		"a parked call fails when a block starts": func(t *testing.T) {
			g := gate(provider.GatesOptions{})
			leave, _ := g.Enter(bg)
			defer leave()
			parked := park(bg, g, nil)
			g.Block(provider.BlockSecondary, time.Hour, time.Time{})
			wantLimited(t, <-parked, time.Hour+time.Second)
		},
		"old budget and a budget out of order": func(t *testing.T) {
			gates := provider.NewGates(provider.GatesOptions{})
			g := gates.Get("github:b", limits)
			gates.Get("github:a", limits).Block(provider.BlockPrimary, time.Hour, time.Time{})
			now := time.Now()
			for _, b := range []wire.CIBudget{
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
			o := provider.GatesOptions{Dir: filepath.Join(t.TempDir(), "gates")}
			want := gate(o).Block(provider.BlockSecondary, 30*time.Second, time.Time{})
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
			if b := g.Block(provider.BlockSecondary, 0, time.Time{}); b.Strikes != 1 {
				t.Error(b.Strikes)
			}
		},
	} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, run) })
	}
}

// answers gives one status for each call and keeps the bodies of the requests.
type answers struct {
	statuses []int
	header   http.Header
	bodies   []string
}

func (a *answers) Do(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	a.bodies = append(a.bodies, string(body))
	status := a.statuses[len(a.bodies)-1]
	return &http.Response{StatusCode: status, Header: a.header, Body: io.NopCloser(strings.NewReader(strconv.Itoa(status)))}, nil
}

func TestGateHTTP(t *testing.T) {
	for name, c := range map[string]struct {
		statuses []int
		maxWait  time.Duration
		reset    time.Duration // of an empty quota
		calls    int
		status   int
		took     time.Duration
	}{
		"429 then 200":    {statuses: []int{429, 200}, maxWait: time.Minute, calls: 2, status: 200, took: 16 * time.Second},
		"three times 429": {statuses: []int{429, 429, 429}, maxWait: time.Minute, calls: 3, status: 429, took: 47 * time.Second},
		"no wait":         {statuses: []int{429}, calls: 1, status: 429},
		"empty quota":     {statuses: []int{429, 200}, maxWait: time.Minute, reset: 40 * time.Second, calls: 2, status: 200, took: 42 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := &answers{statuses: c.statuses, header: http.Header{}}
				if c.reset > 0 {
					base.header.Set("X-RateLimit-Remaining", "0")
					base.header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(c.reset).Unix(), 10))
				}
				g := gate(provider.GatesOptions{}, func(l *provider.Limits) { l.MaxWait = c.maxWait })
				req, _ := http.NewRequest(http.MethodPost, "https://x.test/a", strings.NewReader("hello"))
				start := time.Now()
				resp, err := provider.GateHTTP(g, base).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				got, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != c.status || string(got) != strconv.Itoa(c.status) || time.Since(start) != c.took {
					t.Error(resp.StatusCode, string(got), time.Since(start))
				}
				if !slices.Equal(base.bodies, slices.Repeat([]string{"hello"}, c.calls)) {
					t.Error(base.bodies)
				}
			})
		})
	}
}

func TestGateLogsTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		ctx := obs.WithTrace(obs.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&out, nil))), obs.NewTrace())
		base := &answers{statuses: []int{429, 200}, header: http.Header{}}
		g := gate(provider.GatesOptions{}, func(l *provider.Limits) { l.MaxWait = time.Minute })
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://x.test/a?token=abc", nil)
		if _, err := provider.GateHTTP(g, base).Do(req); err != nil {
			t.Fatal(err)
		}
		// A read is at debug. It is at info here, because it waited.
		for _, want := range []string{"level=INFO", "msg=vendor", "waited_ms=16000", "path=/a ", "status=200", "trace=" + obs.Trace(ctx)} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("no %q in %q", want, out.String())
			}
		}
		if req.Header.Get("Traceparent") != "" {
			t.Error("the vendor got the trace")
		}
	})
}
