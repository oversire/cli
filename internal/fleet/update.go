package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
)

// The last self-update check of a daemon. Absent before the first check, and on a dev build.
//
//contract:daemon
type UpdateStatus struct {
	CheckedAt time.Time `json:"checkedAt"`
	// The version of the latest release.
	Latest string `json:"latest,omitempty"`
	// The version that the check installed. The daemon restarts with it.
	Installed string `json:"installed,omitempty"`
	// Why the check or the install failed, and what to do.
	Error string `json:"error,omitempty"`
	// What fixes the failure. Open set: move (the folder of the binary is not writable; move the install to
	// ~/.local/bin).
	Fix string `json:"fix,omitempty"` // an UpdateFix value
}

// The values of UpdateStatus.Fix. The set is open.
const UpdateFixMove = "move" // the folder of the binary is not writable: move the install to ~/.local/bin

// Result is one check. Installed is empty when this build is the latest.
// After a move, Exe is the new binary and From is the old one. Both are empty for an install in place.
type Result struct {
	Latest, Installed string
	Exe, From         string
}

// WriteError is a binary folder that the user cannot write. Move is the folder of a failed move, if any.
type WriteError struct {
	Dir  string
	Exe  string
	Move string
	Err  error
}

func (e *WriteError) Error() string {
	msg := fmt.Sprintf("update: no write access to %s. Give your user write access to it, or remove %s and install the CLI again with install.sh", e.Dir, e.Exe)
	if e.Move != "" {
		msg += fmt.Sprintf(", and the move to %s failed: %v", e.Move, e.Err)
	}
	return msg
}

func (e *WriteError) Unwrap() error { return e.Err }

// ErrDev: a dev build does not update.
var ErrDev = errors.New("update: a dev build does not update")

const (
	firstCheck  = time.Minute
	memberEvery = 6 * time.Hour
	leadEvery   = 30 * time.Minute
	// followGap is the first gap between two hints for one home version. It doubles up to leadEvery.
	// The redirect of LatestURL can give the old tag for some time after a release.
	followGap = time.Minute
)

// Checker installs a newer release (selfupdate.Updater).
type Checker interface {
	Check(ctx context.Context) (Result, error)
}

// eventAdder takes the event rows of the loop (session.Writer).
type eventAdder interface {
	AddSession(ctx context.Context, session string, d event.Draft)
}

// updateGroup tells the loop its place in the group (Syncer).
type updateGroup interface {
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
	events    eventAdder
	group     updateGroup

	run      sync.Mutex // one check at a time
	mu       sync.Mutex
	status   *UpdateStatus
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
func (l *Loop) WithEvents(a eventAdder) *Loop {
	l.events = a
	return l
}

// WithGroup sets the group. The home checks more often than a member. Call it before Run.
func (l *Loop) WithGroup(g updateGroup) *Loop {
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
		l.events.AddSession(ctx, "", event.Draft{ID: "daemon:updated:" + l.current + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
			Kind: KindDaemonUpdated, Via: "daemon", ActorType: event.ActorSystem,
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
func (l *Loop) Status() *UpdateStatus {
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
			l.HandOver(ctx)
			return
		}
		timer.Reset(l.every())
	}
}

// Check runs one check now. After an install, the caller calls HandOver when it has answered its client.
func (l *Loop) Check(ctx context.Context) (UpdateStatus, error) {
	l.run.Lock()
	defer l.run.Unlock()
	r, err := l.u.Check(ctx)
	if errors.Is(err, ErrDev) {
		return UpdateStatus{CheckedAt: l.clock(), Error: err.Error()}, err
	}
	s := UpdateStatus{CheckedAt: l.clock(), Latest: r.Latest, Installed: r.Installed}
	if err != nil {
		s.Error = err.Error()
		var we *WriteError
		if errors.As(err, &we) {
			s.Fix = UpdateFixMove
		}
		// The line has no trace of the request that asked for the check.
		l.Log.WarnContext(context.Background(), "update check failed", "err", err)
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
func (l *Loop) failed(ctx context.Context, s UpdateStatus) {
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
	l.events.AddSession(ctx, "", event.Draft{ID: "daemon:update_failed:" + s.Latest + ":" + strconv.FormatInt(s.CheckedAt.UnixMilli(), 10), At: s.CheckedAt,
		Kind: KindDaemonUpdateFailed, Via: "daemon", ActorType: event.ActorSystem,
		Summary: app.ClipWithEllipsis(summary, 200), Payload: raw})
}

// HandOver gives the install of the last check to Installed. After a move, it writes the daemon.moved row first.
func (l *Loop) HandOver(ctx context.Context) {
	l.mu.Lock()
	r := l.last
	l.mu.Unlock()
	if r.Exe != "" && l.events != nil {
		now := l.clock()
		pl, _ := json.Marshal(map[string]string{"from": r.From, "to": r.Exe, "version": r.Installed, "reason": "no-write-access"})
		l.events.AddSession(ctx, "", event.Draft{ID: "daemon:moved:" + r.Installed + ":" + strconv.FormatInt(now.UnixMilli(), 10), At: now,
			Kind: KindDaemonMoved, Via: "daemon", ActorType: event.ActorSystem,
			Summary: "Moved oversire from " + filepath.Dir(r.From) + " to " + filepath.Dir(r.Exe) + ": no write access", Payload: pl})
	}
	select {
	case l.installed <- r:
	default:
	}
}

// HintMember asks a member of the group to check now. known is false also when the loop has no group.
func (l *Loop) HintMember(ctx context.Context, machine string) (known, sent bool) {
	if l.group == nil {
		return false, false
	}
	return l.group.HintUpdate(ctx, machine)
}
