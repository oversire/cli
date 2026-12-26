package notices

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/settings"
)

// A test run that waits queueStuck makes the queue stuck. It stays stuck while a run waits queueFree.
const (
	queueStuck = 15 * time.Minute
	queueFree  = 5 * time.Minute
)

// states gives a notice for each cause that holds now: a problem, a join request and a stalled or stuck test.
func (d *Desk) states(ctx context.Context) []*notice {
	set := d.s.Settings()
	out := d.problemStates(set)
	out = append(out, d.ownerStates(set)...)
	out = append(out, d.joinStates(set)...)
	return append(out, d.testStates(ctx, set)...)
}

func (d *Desk) problemStates(set settings.Settings) (out []*notice) {
	for _, p := range d.s.Problems() {
		update := p.ID == "update"
		if !update && !set.Notices.CI.Problems {
			continue
		}
		var buttons []Button
		if !update {
			buttons = []Button{route("Open logs", "settings/logs")}
		}
		out = append(out, &notice{source: "problem", buttons: buttons, Notice: Notice{ID: ID("problem-" + p.ID), At: p.Since,
			Title: "⚠ " + p.Subject + " fails · " + p.Host, Subtitle: "Since " + p.Since.Local().Format("15:04"), Body: excerpt(p.Message, 200),
			Level: NoticeActive, Sound: fails.on(set.Notices.Sound), Route: p.Route}})
	}
	return out
}

// ownerStates tells that the home has no state. An app that is gone can leave it so: nothing runs until take-state.
func (d *Desk) ownerStates(set settings.Settings) []*notice {
	st := d.s.State()
	if st.Owner != fleet.OwnerNone {
		return nil
	}
	return []*notice{{source: "state", Notice: Notice{ID: ID("state"), At: d.now().UTC(), Title: "⚠ Automations are off", Body: st.Text,
		Level: NoticeActive, Sound: fails.on(set.Notices.Sound), Route: "settings/machines"}}}
}

func (d *Desk) joinStates(set settings.Settings) (out []*notice) {
	for _, j := range d.s.Joins() {
		act := "/v1/group/requests/" + url.PathEscape(j.Request) + "/"
		approve, deny := call("Approve", post(act+"approve", nil)), call("Deny", post(act+"deny", nil))
		approve.HomeOnly, deny.HomeOnly, deny.Destructive = true, true, true
		out = append(out, &notice{source: "join", buttons: []Button{approve, deny}, Notice: Notice{ID: ID("join-" + j.Request),
			At: d.now().UTC(), Title: "⊕ Join request · " + j.Machine,
			Body:  "Code " + j.Confirm + ". Check that the same code shows on " + j.Machine + ".",
			Level: NoticeTimeSensitive, Sound: asks.on(set.Notices.Sound), Route: "settings/machines"}})
	}
	return out
}

// testStates gives a notice for each stalled test, then one for each machine with a stuck queue.
func (d *Desk) testStates(ctx context.Context, set settings.Settings) (out []*notice) {
	queued := map[string][]checks.VerifyRun{}
	for _, r := range d.s.Runs(ctx) {
		switch {
		case r.Stalled() && !muted(set, "", r.Machine):
			repo := path.Base(r.Repo)
			out = append(out, &notice{source: "stall", Notice: Notice{ID: ID("verify-stall:" + r.ID), At: r.Stall.Since,
				Title: "⚠ Verify stalled · " + repo, Subtitle: r.Tool + " · on " + r.Machine, Body: excerpt(r.Stall.Hint, 200), Thread: repo,
				Level: NoticeActive, Sound: fails.on(set.Notices.Sound), Route: "run/verify/" + r.ID}})
		case r.State == checks.VerifyQueued && (r.Requester == "" || r.Requester == r.Machine) && !muted(set, "", r.Machine):
			queued[r.Machine] = append(queued[r.Machine], r)
		}
	}
	for _, machine := range slices.Sorted(maps.Keys(queued)) {
		if n := d.queueState(set, machine, queued[machine]); n != nil {
			out = append(out, n)
		}
	}
	return out
}

// queueState gives the notice of the runs that wait on machine, or nil for a short wait.
func (d *Desk) queueState(set settings.Settings, machine string, runs []checks.VerifyRun) *notice {
	oldest := slices.MinFunc(runs, func(a, b checks.VerifyRun) int { return a.QueuedAt.Compare(b.QueuedAt) }).QueuedAt
	wait := d.now().Sub(oldest)
	if wait < queueFree {
		return nil
	}
	waits := "runs wait"
	if len(runs) == 1 {
		waits = "run waits"
	}
	return &notice{source: "queue", hold: wait < queueStuck, Notice: Notice{ID: ID("verify-queue:" + machine), At: oldest.Add(queueStuck),
		Title: "⚠ Verify queue is stuck · " + machine, Body: fmt.Sprintf("%d %s · the oldest for %d min.", len(runs), waits, int(wait.Minutes())),
		Level: NoticeActive, Sound: fails.on(set.Notices.Sound), Route: "runs"}}
}

// keep opens a notice for each new cause, and closes the notice of a cause that went away. The caller holds mu.
func (d *Desk) keep(states []*notice) {
	present := map[string]bool{}
	for _, n := range states {
		present[n.ID] = true
		if d.known[n.ID] || n.hold {
			continue
		}
		d.known[n.ID] = true
		// A cause from before the start of the daemon tells nothing new.
		if !d.read && d.now().Sub(n.At) > fresh {
			continue
		}
		d.put(n)
	}
	for id := range d.known {
		if !present[id] {
			delete(d.known, id)
			d.drop(id)
		}
	}
}
