package automation_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/automation"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

type flakyRig struct {
	*rig
	list   []checks.CIRun
	marks  fleet.Collection[ai.AIOutput]
	reruns []string // the ids of the runs that ran again
	refuse error    // the answer of each re-run
	busy   bool     // an agent is on each run
}

const flakyRepo = "o/app"

// run adds a finished run of the workflow "test" that ended ago before now, in place of the run with the same id.
func (r *flakyRig) run(id, sha, conclusion string, attempt int, ago time.Duration) {
	at := r.now.Add(-ago).Format(time.RFC3339)
	r.list = append(slices.DeleteFunc(r.list, func(x checks.CIRun) bool { return x.ID == id }),
		checks.CIRun{ID: id, Name: "test", Status: "completed", Conclusion: conclusion, HeadSha: sha, Attempt: attempt,
			URL: "https://code.fake/runs/" + id, CreatedAt: at, UpdatedAt: at})
}

// job is new for each call, as after a restart.
func (r *flakyRig) job() *automation.Flaky {
	return automation.NewFlaky(r.deps(), func() map[string][]checks.CIRun { return map[string][]checks.CIRun{flakyRepo: r.list} }, r.marks,
		func(string, checks.CIRun) bool { return r.busy },
		func(_ context.Context, who event.Actor, a ci.RunAsk) (checks.CIActionResult, error) {
			if who != (event.Actor{Type: event.ActorSystem, Name: "flaky", Via: "daemon"}) || a.Repo != flakyRepo || !a.Failed {
				r.t.Errorf("re-run: %+v by %+v", a, who)
			}
			r.reruns = append(r.reruns, a.Run)
			return checks.CIActionResult{}, r.refuse
		})
}

func (r *flakyRig) look() {
	r.t.Helper()
	if err := r.job().Look(r.t.Context()); (err != nil) != (r.refuse != nil) {
		r.t.Fatalf("look: %v", err)
	}
}

// learnt gives the workflow its mark: one commit failed and then passed.
func (r *flakyRig) learnt(ago time.Duration) {
	r.run("1", "a", "failure", 1, ago+time.Minute)
	r.run("2", "a", "success", 1, ago)
	r.look()
}

func TestFlaky(t *testing.T) {
	const day = 24 * time.Hour
	for _, c := range []struct {
		name   string
		run    func(r *flakyRig)
		reruns []string
		takes  bool // of run 3, after the case
		marked bool
	}{
		{name: "learns from two runs of one commit", reruns: []string{"3"}, takes: true, marked: true, run: func(r *flakyRig) {
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 1, time.Minute)
			if !r.job().Takes(flakyRepo, r.list[2]) {
				r.t.Error("the job does not take a new failure before its look")
			}
			r.look()
		}},
		{name: "learns from a later attempt", reruns: []string{"3"}, takes: true, marked: true, run: func(r *flakyRig) {
			r.run("1", "a", "failure", 1, 2*day)
			r.look()
			r.run("1", "a", "success", 2, time.Hour)
			r.look()
			r.run("3", "b", "failure", 1, time.Minute)
			r.look()
		}},
		{name: "a pass of another commit is no mark", run: func(r *flakyRig) {
			r.run("1", "a", "failure", 1, time.Hour)
			r.run("2", "b", "success", 1, time.Minute)
			r.run("3", "c", "failure", 1, time.Minute)
			r.look()
		}},
		{name: "one new run and no second one", reruns: []string{"3"}, takes: true, marked: true, run: func(r *flakyRig) {
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 1, time.Minute)
			r.look()
			r.look()
		}},
		{name: "a refused re-run has no second try", reruns: []string{"3"}, takes: true, marked: true, run: func(r *flakyRig) {
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 1, time.Minute)
			r.refuse = &vendors.Error{Kind: vendors.ErrForbidden}
			r.look()
			r.refuse = nil
			r.look()
		}},
		{name: "a mark of 15 days", run: func(r *flakyRig) {
			r.learnt(time.Hour)
			r.now = r.now.Add(15 * day)
			r.run("3", "b", "failure", 1, time.Minute)
			r.look()
		}},
		{name: "an agent watches", marked: true, run: func(r *flakyRig) {
			r.learnt(time.Hour)
			r.busy = true
			r.run("3", "b", "failure", 1, time.Minute)
			r.look()
		}},
		{name: "attempt 2", marked: true, run: func(r *flakyRig) {
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 2, time.Minute)
			r.look()
		}},
		{name: "the setting is off", run: func(r *flakyRig) {
			_, err := r.settings.Edit(r.t.Context(), event.Actor{Type: event.ActorHuman}, settings.AIJobs, func(v map[string]any) error {
				v["flaky"] = false
				return nil
			})
			r.must(err)
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 1, time.Minute)
			r.look()
		}},
		{name: "no ownership", run: func(r *flakyRig) {
			r.owns = false
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 1, time.Minute)
			r.look()
		}},
		{name: "an old failure at the first look", marked: true, run: func(r *flakyRig) {
			r.since = r.now
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 1, 11*time.Minute)
			r.look()
		}},
		{name: "a failure of a short time before the start", reruns: []string{"3"}, takes: true, marked: true, run: func(r *flakyRig) {
			r.since = r.now
			r.learnt(time.Hour)
			r.run("3", "b", "failure", 1, 9*time.Minute)
			r.look()
		}},
		{name: "a re-run of the old daemon does not come again after the copy", reruns: []string{"4"}, takes: true, marked: true, run: func(r *flakyRig) {
			// The mark of the workflow is a record of the home store. The re-run is in the old file.
			r.must(r.marks.Put("ci-flaky:o/app|test", ai.AIOutput{ID: "ci-flaky:o/app|test", Kind: "ci-flaky", Subject: "o/app|test",
				Body: json.RawMessage("{}"), At: r.now.Add(-time.Hour)}))
			r.oldFile("flaky", `{"retried":["https://code.fake/runs/3"]}`)
			r.run("3", "b", "failure", 1, time.Minute)
			r.run("4", "c", "failure", 1, time.Minute)
			r.look()
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &flakyRig{rig: newRig(t)}
			oplog := fleettest.Records(t, t.TempDir(), webserver.RecordShapes(), func() time.Time { return r.now })
			r.marks = fleet.NewCollection[ai.AIOutput](oplog, "ai-outputs", func() string { return "mbp" })
			c.run(r)
			if !slices.Equal(r.reruns, c.reruns) {
				t.Errorf("re-runs %v, memory %s", r.reruns, r.memory("flaky"))
			}
			i := slices.IndexFunc(r.list, func(x checks.CIRun) bool { return x.ID == "3" })
			if got := r.job().Takes(flakyRepo, r.list[i]); got != c.takes {
				t.Errorf("takes: %v", got)
			}
			rec, ok, err := r.marks.Get("ci-flaky:o/app|test")
			r.must(err)
			if ok != c.marked || ok && (rec.Kind != "ci-flaky" || rec.Subject != "o/app|test" || rec.Hash != "" || string(rec.Body) != "{}") {
				t.Errorf("mark: %v %+v", ok, rec)
			}
		})
	}
}
