package queue_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/session"
)

// view gives queue.view as one line for each thing that the queue pages show.
func (r *rig) view(args string) string {
	r.t.Helper()
	res := r.call("queue.view", args, "")
	var v queue.QueueView
	if res.Status != app.AppCallOK {
		r.t.Fatal(res.Summary)
	}
	if err := app.Decode(res.Data, &v); err != nil {
		r.t.Fatal(err)
	}
	out := []string{res.Summary}
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	for _, p := range v.Projects {
		add("%s %q slots %d autopilot %s error %q", p.Key, p.Name, p.Slots, p.Autopilot.State, p.PlanError)
		if a := p.Autopilot.Ask; a != nil {
			add("ask %s %s", a.Agent, a.State)
		}
		for _, i := range p.Lane.Running {
			add("runs %s %q", i.Key, i.Title)
		}
		for _, e := range p.Lane.Entries {
			add("entry %s %s held=%t %q", e.Key, e.Why, e.Held, e.Waits)
		}
		for _, row := range p.Order {
			if len(out) < 40 && (row.Key == "FAKE-3" || row.Key == "FAKE-9") {
				add("order %s %q %s %q unblocks %d", row.Key, row.Title, row.Why, row.Hold, row.Unblocks)
			}
		}
		for _, n := range p.Needs {
			add("needs %s %s", n.Key, n.Reason)
		}
		for _, s := range p.Suggestions {
			add("change %s %q lines %d: %s", s.ID, s.Overlaps, len(s.Lines), s.Lines[0].Text)
		}
	}
	return strings.Join(out, "\n")
}

func TestQueueView(t *testing.T) {
	r := newRig(t)
	r.pilot()
	want := func(args string, lines ...string) {
		t.Helper()
		if got := r.view(args); got != strings.Join(lines, "\n") {
			t.Errorf("%s:\n%s", args, got)
		}
	}
	want(`{}`, "2 projects.",
		`APP "APP" slots 3 autopilot off error "The relations did not load."`,
		`FAKE "FAKE" slots 3 autopilot off error "The relations did not load."`)

	r.read()
	r.lane(entry("7"), entry("9"), entry("1"))
	waiting := liveSession("work:FAKE-4")
	waiting.State = session.PhaseWaiting
	r.self.live = []session.DaemonSession{liveSession("work:FAKE-2"), waiting}
	if res := r.call("autopilot.set", `{"project":"FAKE","on":true}`, "claude"); res.Status != app.AppCallOK {
		t.Fatal(res.Summary)
	}
	subject, _ := json.Marshal(map[string]any{"kind": "project", "ref": fake.Ref})
	put(r, "suggestions", "s1", queue.Suggestion{ID: "s1", Kind: "plan", State: "open", DedupeKey: "d1", Subject: subject, CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), Proposal: json.RawMessage(`{"type":"plan","plan":{"order":[{"item":{"project":{"account":{"provider":"fake-tracker","id":"fake"},"id":"p1","key":"FAKE"},` +
			`"id":"FAKE-4","key":"FAKE-4","url":"https://x/FAKE-4"},"after":{"project":{"account":{"provider":"fake-tracker","id":"fake"},"id":"p1","key":"FAKE"},` +
			`"id":"FAKE-1","key":"FAKE-1","url":"https://x/FAKE-1"},"lane":"fake/p1","reason":"first"}],"relations":[],"areas":[],"triggers":[],` +
			`"overlaps":{"before":1,"after":0}}}`)})

	want(`{"project":"fake"}`, "1 project.",
		`FAKE "FAKE" slots 3 autopilot off error ""`,
		"ask claude waits",
		`runs FAKE-2 "Item FAKE-2"`,
		`runs FAKE-4 "Item FAKE-4"`,
		`entry FAKE-7 slack 8 d held=true "The item is in Backlog, not planned. Plan it first, or set it to Todo to ship it as is."`,
		`entry FAKE-9 slack 5 d held=true "Waits on the open blockers FAKE-5."`,
		`entry FAKE-1 slack 4 d held=false ""`,
		`order FAKE-3 "Item FAKE-3" critical "" unblocks 0`,
		`order FAKE-9 "Item FAKE-9" slack "waits on FAKE-5" unblocks 0`,
		"needs FAKE-4 input",
		`change s1 "lower the overlaps from 1 to 0" lines 1: Move FAKE-4 after FAKE-1.`)
}
