package proc

import (
	"context"
	"log/slog"
	"time"
)

// Child is a child process.
type Child struct {
	PID  int
	Name string
}

// Reaper waits for the children that this process got from the image before an in-place restart.
// It waits only on those pids, so the exit codes of the commands of this image stay intact.
type Reaper struct {
	Every time.Duration
	pids  map[int]string
	log   *slog.Logger
}

func NewReaper(inherited []Child, log *slog.Logger) *Reaper {
	r := &Reaper{Every: 10 * time.Second, pids: map[int]string{}, log: log}
	for _, c := range inherited {
		r.pids[c.PID] = c.Name
	}
	return r
}

// Has tells if an inherited child has this name.
func (r *Reaper) Has(name string) bool {
	for _, n := range r.pids {
		if n == name {
			return true
		}
	}
	return false
}

// Run waits for the inherited children each Every. It ends when none is left or ctx ends.
func (r *Reaper) Run(ctx context.Context) {
	if len(r.pids) == 0 {
		return
	}
	t := time.NewTicker(r.Every)
	defer t.Stop()
	for {
		for pid, name := range r.pids {
			if reaped(pid) {
				r.log.DebugContext(ctx, "reaped an inherited child", "pid", pid, "name", name)
				delete(r.pids, pid)
			}
		}
		if len(r.pids) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
