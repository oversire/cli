package queue_test

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/flow/runbook"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

// pilot adds the Autopilot switch to the table of the rig. change sets the parts that a test fakes.
func (r *rig) pilot(change ...func(*queue.AutopilotOptions)) *queue.Autopilot {
	o := queue.AutopilotOptions{Queue: r.q, Board: r.board, Settings: r.set, Books: r.books, Machine: "mbp",
		Records: fleet.NewCollection[queue.QueueAutopilot](r.oplog, "queue-autopilot", device),
		Items:   fleet.NewCollection[queue.QueueAutopilotItem](r.oplog, "queue-autopilot-items", device),
		Global:  fleet.NewCollection[queue.QueueAutopilotGlobal](r.oplog, "queue-autopilot-global", device),
		Rows: func(context.Context, string) ([]event.Record, error) {
			var out []event.Record
			for _, d := range r.rows.Drafts() {
				if d.Kind == queue.KindAutopilotItemStarted {
					out = append(out, event.Record{EventDraft: d})
				}
			}
			return out, nil
		},
		Now: func() time.Time { return r.at }}
	for _, f := range change {
		f(&o)
	}
	a := queue.NewAutopilot(o)
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	r.acts.Add(r.q.Actions()...)
	r.acts.Add(a.Actions()...)
	return a
}

// project changes the settings of the project FAKE.
func (r *rig) project(change func(map[string]any)) {
	r.edit(settings.Projects, func(v map[string]any) {
		all, _ := v["settings"].(map[string]any)
		if all == nil {
			all = map[string]any{}
		}
		p, _ := all["FAKE"].(map[string]any)
		if p == nil {
			p = map[string]any{}
		}
		change(p)
		all["FAKE"], v["settings"] = p, all
	})
}

// status gives the data of a call that ran.
func status[T any](r *rig, id, args string) T {
	r.t.Helper()
	res := r.call(id, args, "")
	var out T
	if res.Status != app.AppCallOK || json.Unmarshal(res.Data, &out) != nil {
		r.t.Fatal(id, res.Status, res.Summary)
	}
	return out
}

func TestAutopilot(t *testing.T) {
	r := newRig(t)
	r.pilot()
	kinds := []string{queue.KindAutopilotTurnedOn, queue.KindAutopilotTurnedOff, queue.KindAutopilotPaused, queue.KindAutopilotResumed,
		queue.KindAutopilotDeclined, queue.KindAutopilotPausedAll, queue.KindAutopilotResumedAll, queue.KindAutopilotItemSkipped,
		settings.KindProjectSettingsChanged}
	seen := len(r.summaries(kinds...))
	const fk = `{"project":"FAKE"`
	for _, row := range []struct {
		id, args, agent, want string
		refused               bool
		rows                  []string
		before                func()
	}{
		{id: "autopilot.get", args: fk + `}`, want: "Autopilot off · FAKE"},
		{id: "autopilot.set", args: fk + `}`, refused: true, want: "Give on: true or false."},
		{id: "autopilot.set", args: fk + `,"on":true,"epic":"FAKE-E1","keys":["FAKE-1"]}`, refused: true, want: "Give --epic or --keys, not both."},
		{id: "autopilot.set", args: fk + `,"on":true,"keys":["FAKE-99"]}`, refused: true, want: "OverSire has no loaded item FAKE-99."},
		{id: "autopilot.set", args: fk + `,"on":true,"plans":"x"}`, refused: true, want: "plans is auto or review."},
		{id: "autopilot.set", args: `{"project":"APP","on":true}`, refused: true, want: "app has no Orca workspace. Set it in Settings › Projects."},
		{id: "autopilot.set", args: `{"project":"NOPE","on":true}`, refused: true, want: "OverSire has no loaded project NOPE."},
		{id: "autopilot.set", args: `{"dirs":["/tmp/x"],"on":true}`, refused: true,
			want: "Give --project. No project has this folder as your workspace."},
		{id: "autopilot.resume", args: fk + `}`, want: "Autopilot of FAKE was not paused."},
		{id: "autopilot.pause", args: fk + `,"for":"1h"}`, refused: true, want: "Autopilot is off for fake."},
		{id: "autopilot.pause", args: fk + `,"for":"8d"}`, refused: true,
			want: "Give 1h to 72h, 1d to 7d, until HH:MM, until tomorrow, or until mon to sun."},
		{id: "autopilot.set", args: `{"dirs":["/code/fake/.wt/x"],"on":true,"slots":2}`, want: "Autopilot of FAKE is on.",
			rows: []string{"Autopilot of FAKE on, 2 slots"}},
		{id: "autopilot.set", args: fk + `,"on":true}`, want: "Autopilot of FAKE is on."},
		{id: "autopilot.get", args: fk + `}`, want: "Autopilot on · FAKE · 0 of 2 slots busy"},
		{id: "autopilot.pause", args: fk + `,"for":"until 12:00"}`, want: "Autopilot of FAKE is paused.",
			rows: []string{"Autopilot of FAKE paused until 12:00"}},
		{id: "autopilot.get", args: fk + `}`, want: "Autopilot paused until 12:00 · FAKE"},
		{id: "autopilot.pauseAll", args: `{"for":"1d"}`, want: "All projects are paused until Fri 10:00.",
			rows: []string{"All projects paused until Fri 10:00"}},
		{id: "autopilot.get", args: fk + `}`, want: "Autopilot paused until Fri 10:00 in all projects · FAKE"},
		{id: "autopilot.list", args: `{}`, want: "Autopilot on in 1 project · all paused until Fri 10:00"},
		{id: "autopilot.resumeAll", want: "All projects are resumed.", rows: []string{"All projects resumed"}},
		{id: "autopilot.resumeAll", want: "No global pause."},
		{id: "autopilot.resume", args: fk + `}`, want: "Autopilot of FAKE is resumed.", rows: []string{"Autopilot of FAKE resumed"}},
		{id: "autopilot.skip", args: `{}`, refused: true, want: "Give the key of an item, for example OVERSIRE-12."},
		{id: "autopilot.skip", args: `{"key":"FAKE-99"}`, refused: true, want: "OverSire has no loaded item FAKE-99."},
		{id: "autopilot.skip", args: `{"key":"fake-3"}`, want: "FAKE-3 is skipped until the next turn on.",
			rows: []string{"FAKE-3 skipped until the next turn on"}},
		{id: "autopilot.set", args: fk + `,"on":false}`, want: "Autopilot of FAKE is off.", rows: []string{"Autopilot of FAKE off"}},
		{id: "autopilot.set", args: fk + `,"on":false}`, want: "Autopilot of FAKE was off."},
		{id: "autopilot.set", args: fk + `,"on":false,"plans":"review"}`, want: "In FAKE, a plan that passes its review stops for you.",
			rows: []string{"Settings of FAKE changed: autopilotPlans"}},
		{id: "autopilot.set", args: fk + `,"on":true,"epic":"FAKE-E1"}`, agent: "claude",
			want: "Autopilot of FAKE waits for your yes in OverSire."},
		{id: "autopilot.set", args: fk + `,"on":true,"slots":4}`, agent: "codex", want: "Autopilot of FAKE waits for your yes in OverSire."},
		{id: "autopilot.answer", args: fk + `,"answer":"yes"}`, agent: "claude", refused: true,
			want: "An agent cannot run autopilot.answer. Ask the user to run it."},
		{id: "autopilot.answer", args: fk + `,"answer":"maybe"}`, refused: true, want: "answer is yes, no or always."},
		// The question stays after a start of the daemon.
		{id: "autopilot.answer", args: fk + `,"answer":"no"}`, before: func() { r.open(); r.pilot() },
			want: "You said no. Autopilot of FAKE does not change.", rows: []string{"Autopilot of FAKE declined for claude"}},
		{id: "autopilot.answer", args: fk + `,"answer":"yes"}`, refused: true, want: "No agent waits for an answer in FAKE."},
		{id: "autopilot.set", args: fk + `,"on":true,"epic":"FAKE-E1"}`, agent: "claude",
			want: "Autopilot of FAKE waits for your yes in OverSire."},
		{id: "autopilot.answer", args: fk + `,"answer":"yes"}`, want: "Autopilot of FAKE is on.",
			rows: []string{"Autopilot of FAKE on, 2 slots, epic FAKE-E1 (the agent asked, you confirmed)"}},
		{id: "autopilot.set", args: fk + `,"on":false}`, want: "Autopilot of FAKE is off.", rows: []string{"Autopilot of FAKE off"}},
		{id: "autopilot.set", args: fk + `,"on":true}`, agent: "claude", want: "Autopilot of FAKE waits for your yes in OverSire."},
		{id: "autopilot.answer", args: fk + `,"answer":"always"}`, want: "Autopilot of FAKE is on.",
			rows: []string{"Settings of FAKE changed: autopilotAgents", "Autopilot of FAKE on, 2 slots (the agent asked, you confirmed)"}},
		{id: "autopilot.set", args: fk + `,"on":true,"keys":["fake-1"]}`, agent: "claude", want: "Autopilot of FAKE is on.",
			rows: []string{"Autopilot of FAKE on, 2 slots, 1 item (the agent asked)"}},
		{id: "autopilot.agents", args: fk + `,"on":false}`, agent: "claude", want: "An agent asks before it turns on autopilot of FAKE.",
			rows: []string{"Settings of FAKE changed: autopilotAgents"}},
		{id: "autopilot.agents", args: fk + `,"on":false}`, want: "An agent asks before it turns on autopilot of FAKE."},
		{id: "autopilot.set", args: fk + `,"on":true}`, refused: true, before: func() {
			r.project(func(p map[string]any) { p["review"] = map[string]any{"mode": "pr"} })
		}, want: "fake reviews code in pull requests. Autopilot merges only on the home."},
		{id: "autopilot.set", args: fk + `,"on":true}`, refused: true, before: func() {
			r.project(func(p map[string]any) { delete(p, "review") })
			r.pilot(func(o *queue.AutopilotOptions) { o.Ready = func() bool { return false } })
		}, want: "No daemon answers on this Mac."},
		{id: "autopilot.set", args: fk + `,"on":true}`, refused: true, before: func() {
			r.pilot()
			r.edit(settings.Projects, func(v map[string]any) { v["runtime"] = map[string]any{"agent": "claude", "runbooks": []any{}} })
		}, want: "fake has no Ship runbook. Set it in Settings › Runbooks."},
	} {
		if row.before != nil {
			row.before()
			seen = len(r.summaries(kinds...))
		}
		res := r.call(row.id, row.args, row.agent)
		want := app.AppCallOK
		if row.refused {
			want = app.AppCallNotAllowed
		}
		if res.Status != want || res.Summary != row.want {
			t.Fatalf("%s %s: %s %q, want %q", row.id, row.args, res.Status, res.Summary, row.want)
		}
		all := r.summaries(kinds...)
		if got := all[seen:]; !slices.Equal(got, row.rows) {
			t.Fatalf("%s %s: rows %q, want %q", row.id, row.args, got, row.rows)
		}
		seen = len(all)
	}
}

func TestAutopilotStatus(t *testing.T) {
	r := newRig(t)
	r.read()
	a := r.pilot()
	r.call("autopilot.set", `{"project":"FAKE","on":true,"slots":2}`, "")
	st := status[queue.AutopilotStatus](r, "autopilot.get", `{"project":"FAKE"}`)
	if st.State != "on" || st.Slots != 2 || st.RunsOn != "mbp" || st.Ready == 0 || st.Waiting == 0 || len(st.Next) != 5 || st.ForecastEnd == "" ||
		st.Running != nil || st.Limited != nil || st.Note != "" || st.Refusal != "" {
		t.Fatalf("%+v", st)
	}
	// A record of an old app has no ask, and it drops the ask of the switch: the next ask of an agent works.
	old, _, err := a.State("FAKE")
	if err != nil || old.Mode != "on" || old.Ask != nil {
		t.Fatal(old, err)
	}
	old.Mode = "off"
	put(r, "queue-autopilot", pk, old)
	r.call("autopilot.set", `{"project":"FAKE","on":true}`, "claude")
	if st := status[queue.AutopilotStatus](r, "autopilot.get", `{"project":"FAKE"}`); st.State != "off" || st.Ask == nil || st.Ask.State != "waits" {
		t.Fatalf("%+v", st)
	}
	// The status shows an answer for 10 minutes.
	r.call("autopilot.answer", `{"project":"FAKE","answer":"no"}`, "")
	for _, row := range []struct {
		after time.Duration
		ask   bool
	}{{9 * time.Minute, true}, {11 * time.Minute, false}} {
		r.at = now.Add(row.after)
		if st := status[queue.AutopilotStatus](r, "autopilot.get", `{"project":"FAKE"}`); (st.Ask != nil) != row.ask {
			t.Fatalf("%s: %+v", row.after, st.Ask)
		}
	}
	r.at = now

	// The parts that the engine gives: a limit, a hold of the pace and a run on another machine.
	reset := now.Add(2 * time.Hour)
	r.pilot(func(o *queue.AutopilotOptions) {
		o.Limits = func() []queue.AutopilotLimited {
			return []queue.AutopilotLimited{{Agent: "claude", ResetsAt: &reset}, {Agent: "codex", ResetsAt: &reset, Why: "ahead"}}
		}
		o.Holds = func(string) []queue.AutopilotHold {
			return []queue.AutopilotHold{{Step: "ship", Agents: []string{"codex"}}, {Step: "plan", Agents: []string{"claude"}}}
		}
		o.Runs = func(context.Context) ([]runbook.RunbookRun, error) {
			return []runbook.RunbookRun{{Item: session.ItemRef{Key: "FAKE-1"}, Machine: "mini", WorkDir: "/w/.wt/fake-1", Current: "b",
				Runbook: settings.Runbook{ID: "ship", Steps: []settings.RunbookStep{{ID: "a"}, {ID: "b", Name: "Review", Agent: "codex"}}}}}, nil
		}
	})
	r.call("autopilot.set", `{"project":"FAKE","on":true}`, "")
	item := func(n, state string) queue.QueueAutopilotItem {
		return queue.QueueAutopilotItem{Key: "FAKE-" + n, Project: pk, Step: "ship", State: state, StartedAt: now.Add(-time.Hour), UpdatedAt: now}
	}
	for _, i := range []queue.QueueAutopilotItem{item("1", "running"), item("2", "waits"), item("3", "merged"), item("4", "running")} {
		put(r, "queue-autopilot-items", i.Key, i)
	}
	payload := json.RawMessage(`{"project":"FAKE","step":"plan","runbook":"plan"}`)
	r.rows.Append(t.Context(), []event.Draft{{Kind: queue.KindAutopilotItemStarted, Item: "FAKE-3", Payload: payload},
		{Kind: queue.KindAutopilotItemStarted, Item: "FAKE-4", Payload: payload}})
	st = status[queue.AutopilotStatus](r, "autopilot.get", `{"project":"FAKE"}`)
	since := now.Add(-time.Hour)
	running := []queue.AutopilotRunning{
		{Key: "FAKE-1", Step: "ship", Runbook: "ship", Position: 2, Steps: 2, StepName: "Review", Agent: "codex", Group: "/w/.wt/fake-1", Since: &since},
		{Key: "FAKE-4", Step: "ship", Runbook: "plan", Since: &since},
	}
	note := "claude is at its account limit until 12:00. A new start that uses it waits for the reset. " +
		"codex is ahead of the pace until 12:00. A new start that uses it waits."
	switch {
	case !reflect.DeepEqual(st.Running, running) || st.Busy != 2 || st.Note != note || len(st.Limited) != 2 || len(st.Holds) != 2:
		t.Fatalf("running %+v, note %q", st.Running, st.Note)
	case len(st.NeedsYou) != 1 || st.NeedsYou[0].Key != "FAKE-2":
		t.Fatalf("needs you %+v", st.NeedsYou)
	case len(st.MergedToday) != 1 || st.MergedToday[0].What != "plan+code" || st.MergedToday[0].Took != 3600:
		t.Fatalf("merged %+v", st.MergedToday)
	case slices.ContainsFunc(st.Next, func(n queue.AutopilotNext) bool { return n.Key == "FAKE-1" || n.Key == "FAKE-4" }):
		t.Fatalf("next %+v", st.Next)
	}
	o := status[queue.AutopilotOverview](r, "autopilot.list", `{"project":"FAKE"}`)
	if o.Here == nil || len(o.Projects) != 1 || o.Projects[0].Busy != 2 || o.Projects[0].NeedsYou != 1 || o.Projects[0].MergedToday != 1 {
		t.Fatalf("%+v", o)
	}
	// The engine turns autopilot off when the scope is done. The row has a fixed id.
	if was, err := a.Off(t.Context(), event.Actor{Type: event.ActorSystem, Name: "autopilot", Via: "daemon"}, "FAKE", "scope-done"); err != nil || !was {
		t.Fatal(was, err)
	}
	if got := r.summaries(queue.KindAutopilotTurnedOff); !slices.Equal(got, []string{"Autopilot of FAKE off: the scope is done"}) {
		t.Fatal(got)
	}
}

func TestPause(t *testing.T) {
	r := newRig(t)
	r.pilot()
	r.call("autopilot.set", `{"project":"FAKE","on":true}`, "")
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-24 is a Thursday.
	for _, zone := range []*time.Location{time.UTC, berlin} {
		day := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, zone) }
		r.at = day(24, 10, 0)
		for spec, want := range map[string]time.Time{
			"1h": day(24, 11, 0), "72h": day(27, 10, 0), "1d": day(25, 10, 0), "7d": day(31, 10, 0),
			"until 12:30": day(24, 12, 30), "until 9:00": day(25, 9, 0), "until tomorrow": day(25, 9, 0),
			"until thu": day(31, 9, 0), "until fri": day(25, 9, 0), "Until Mon": day(28, 9, 0),
		} {
			st := status[queue.AutopilotStatus](r, "autopilot.pause", `{"project":"FAKE","for":"`+spec+`"}`)
			if st.Until == nil || !st.Until.Equal(want) {
				t.Fatalf("%s %s: %v, want %v", zone, spec, st.Until, want)
			}
		}
	}
}

func TestPreview(t *testing.T) {
	r := newRig(t)
	r.read()
	r.pilot()
	b, err := os.ReadFile("testdata/preview.json")
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Args json.RawMessage        `json:"args"`
		Want queue.AutopilotPreview `json:"want"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatal(err)
	}
	got := status[queue.AutopilotPreview](r, "autopilot.preview", string(in.Args))
	if !reflect.DeepEqual(got, in.Want) {
		raw, _ := json.Marshal(got)
		t.Fatal(string(raw))
	}
	if o := status[queue.AutopilotOverview](r, "autopilot.list", `{}`); len(o.Projects) != 0 {
		t.Fatal("a preview wrote a record:", o.Projects)
	}
	res := r.call("autopilot.preview", `{"project":"APP"}`, "")
	if res.Summary != "Dry run for APP: 3 slots, 1 ready item now. Autopilot does not turn on: app has no Orca workspace. Set it in Settings › Projects." {
		t.Fatal(res.Summary)
	}
	r.project(func(p map[string]any) { p["review"] = map[string]any{"mode": "pr"} })
	if pv := status[queue.AutopilotPreview](r, "autopilot.preview", `{"project":"FAKE"}`); pv.Refusal != "fake reviews code in pull requests. Autopilot merges only on the home." {
		t.Fatal(pv.Refusal)
	}
}
