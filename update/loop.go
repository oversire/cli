package update

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	firstCheck  = time.Minute
	memberEvery = 6 * time.Hour
	leadEvery   = 30 * time.Minute
	// followGap is the first gap between two hints for one home version. It doubles up to leadEvery.
	// The redirect of LatestURL can give the old tag for some time after a release.
	followGap = time.Minute
	timeout   = 5 * time.Minute
)

// Checker installs a newer release (Updater).
type Checker interface {
	Check(ctx context.Context) (Result, error)
}

// EventAdder takes the event rows of the loop (capture.Writer).
type EventAdder interface {
	AddSession(ctx context.Context, session string, d wire.EventDraft)
}

// Group tells the loop its place in the group (group.Syncer).
type Group interface {
	Home() bool
	HintUpdates(ctx context.Context)
	HintUpdate(ctx context.Context, machine string) (known, sent bool)
}

// Loop checks for a newer CLI on a timer, on a hub hint and on a request. It keeps the result of the last check.
type Loop struct {
	u       Checker
	current string
	clock   func() time.Time
	Log     *slog.Logger

	hints     chan struct{}
	installed chan Result
	events    EventAdder
	group     Group

	run      sync.Mutex // one check at a time
	mu       sync.Mutex
	status   *wire.UpdateStatus
	last     Result
	followed string    // last home version that made a hint
	followAt time.Time // time of that hint
	followIn time.Duration
}

// NewLoop makes a loop. current is the version that runs.
func NewLoop(u Checker, current string, clock func() time.Time) *Loop {
	if clock == nil {
		clock = time.Now
	}
	return &Loop{u: u, current: current, clock: clock, Log: slog.Default(), hints: make(chan struct{}, 1), installed: make(chan Result, 1)}
}

// WithEvents writes the daemon.moved and daemon.updated rows. nil turns it off. Call it before Run.
func (l *Loop) WithEvents(a EventAdder) *Loop {
	l.events = a
	return l
}

// WithGroup sets the group. The home checks more often than a member. Call it before Run.
func (l *Loop) WithGroup(g Group) *Loop {
	l.group = g
	return l
}

func (l *Loop) every() time.Duration {
	if l.group != nil && l.group.Home() {
		return leadEvery
	}
	return memberEvery
}

// Follow hints a check when the home runs a newer version. While this daemon stays older, it hints again
// for the same version after followGap, and the gap doubles up to leadEvery.
func (l *Loop) Follow(home string) {
	now := l.clock()
	l.mu.Lock()
	hint := false
	switch {
	case !app.Newer(home, l.current):
	case home != l.followed:
		l.followed, l.followIn, hint = home, followGap, true
	case now.Sub(l.followAt) >= l.followIn:
		l.followIn, hint = min(2*l.followIn, leadEvery), true
	}
	if hint {
		l.followAt = now
	}
	l.mu.Unlock()
	if hint {
		l.Hint()
	}
}

// Arrived tells that the daemon starts with a new version: prev ran here before. It writes a daemon.updated row.
// On the home, it then hints the members.
func (l *Loop) Arrived(ctx context.Context, prev string) {
	if !app.Newer(l.current, prev) {
		return
	}
	if l.events != nil {
		now := l.clock()
		exe, _ := os.Executable()
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		pl, _ := json.Marshal(map[string]string{"from": prev, "to": l.current, "exe": exe})
		l.events.AddSession(ctx, "", wire.EventDraft{ID: "daemon:updated:" + l.current + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
			Kind: wire.KindDaemonUpdated, Via: "daemon", ActorType: wire.ActorSystem,
			Summary: "oversire " + prev + " → " + l.current, Payload: pl})
	}
	if l.group != nil && l.group.Home() {
		go l.group.HintUpdates(ctx)
	}
}

// Installed gets the result after an install. The daemon then restarts.
func (l *Loop) Installed() <-chan Result { return l.installed }

// Hint asks for a check now.
func (l *Loop) Hint() {
	select {
	case l.hints <- struct{}{}:
	default:
	}
}

// Status gives the last check. nil before the first check.
func (l *Loop) Status() *wire.UpdateStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.status == nil {
		return nil
	}
	s := *l.status
	return &s
}

// Run checks one minute after the start, then at each interval (see every) and on each hint.
func (l *Loop) Run(ctx context.Context) {
	timer := time.NewTimer(firstCheck)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-l.hints:
		}
		s, err := l.Check(ctx)
		if errors.Is(err, ErrDev) {
			return
		}
		if s.Installed != "" {
			l.done(ctx, l.lastResult())
			return
		}
		timer.Reset(l.every())
	}
}

// Check runs one check now. The caller sends Installed to done after it answers its client.
func (l *Loop) Check(ctx context.Context) (wire.UpdateStatus, error) {
	l.run.Lock()
	defer l.run.Unlock()
	r, err := l.u.Check(ctx)
	if errors.Is(err, ErrDev) {
		return wire.UpdateStatus{CheckedAt: l.clock(), Error: err.Error()}, err
	}
	s := wire.UpdateStatus{CheckedAt: l.clock(), Latest: r.Latest, Installed: r.Installed}
	if err != nil {
		s.Error = err.Error()
		var we *WriteError
		if errors.As(err, &we) {
			s.Fix = wire.UpdateFixMove
		}
		l.Log.Warn("update check failed", "err", err)
	}
	l.mu.Lock()
	fresh := s.Error != "" && (l.status == nil || l.status.Error != s.Error)
	l.status, l.last = &s, r
	l.mu.Unlock()
	if fresh {
		l.failed(ctx, s)
	}
	return s, err
}

// failed writes the daemon.update_failed row. The caller calls it once for each new error text.
func (l *Loop) failed(ctx context.Context, s wire.UpdateStatus) {
	if l.events == nil {
		return
	}
	pl := map[string]string{"error": s.Error}
	summary := "Update failed: " + s.Error
	if s.Latest != "" {
		pl["latest"] = s.Latest
		summary = "Update to " + s.Latest + " failed: " + s.Error
	}
	if s.Fix != "" {
		pl["fix"] = s.Fix
	}
	raw, _ := json.Marshal(pl)
	l.events.AddSession(ctx, "", wire.EventDraft{ID: "daemon:update_failed:" + s.Latest + ":" + strconv.FormatInt(s.CheckedAt.UnixMilli(), 10), At: s.CheckedAt,
		Kind: wire.KindDaemonUpdateFailed, Via: "daemon", ActorType: wire.ActorSystem,
		Summary: cut(summary, 200), Payload: raw})
}

// cut shortens s to n runes.
func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func (l *Loop) lastResult() Result {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

// done hands an install to the daemon. After a move, it writes the daemon.moved row first.
func (l *Loop) done(ctx context.Context, r Result) {
	if r.Exe != "" && l.events != nil {
		now := l.clock()
		pl, _ := json.Marshal(map[string]string{"from": r.From, "to": r.Exe, "version": r.Installed, "reason": "no-write-access"})
		l.events.AddSession(ctx, "", wire.EventDraft{ID: "daemon:moved:" + r.Installed + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
			Kind: wire.KindDaemonMoved, Via: "daemon", ActorType: wire.ActorSystem,
			Summary: "Moved oversire from " + filepath.Dir(r.From) + " to " + filepath.Dir(r.Exe) + ": no write access", Payload: pl})
	}
	select {
	case l.installed <- r:
	default:
	}
}

// Routes: POST /v1/update checks now and answers the UpdateStatus. With ?hint=1 it asks for a check and answers 202 at once.
// With ?machine=NAME the home asks that member to check, and answers 202. home sends this form of a member to the home.
// After an install, the daemon restarts.
func (l *Loop) Routes(home func(http.HandlerFunc) http.HandlerFunc) []server.Route {
	member := home(func(w http.ResponseWriter, r *http.Request) {
		machine := r.URL.Query().Get("machine")
		known, sent := false, false
		if l.group != nil {
			known, sent = l.group.HintUpdate(r.Context(), machine)
		}
		switch {
		case !known:
			server.WriteError(w, http.StatusNotFound, "The group has no other machine "+machine+".")
		case !sent:
			server.WriteError(w, http.StatusBadGateway, machine+" does not answer. It updates when it sees the home again.")
		default:
			server.WriteJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
		}
	})
	return []server.Route{{Pattern: "POST /v1/update", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("machine") {
			member(w, r)
			return
		}
		if r.URL.Query().Get("hint") == "1" {
			l.Hint()
			server.WriteJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), timeout)
		defer cancel()
		s, _ := l.Check(ctx)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s)
		if s.Installed != "" {
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			l.done(r.Context(), l.lastResult())
		}
	}}}
}
