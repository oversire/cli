package views_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/tracker/work"
)

func TestProjectPlanView(t *testing.T) {
	today := func() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.Local) }
	r := newPlanRig(t, today, nil, demoSignals(), "plan_demo.json", "plan_cases.json")
	// 431 → 433 is also 431 → 432 → 433. OPS-50 blocks an item of another project.
	r.tracker.by["OVERSIRE-433"] = []string{"OVERSIRE-432", "OVERSIRE-431"}
	r.tracker.out["OPS-50"] = []string{"OVERSIRE-431"}
	r.loadRelations()
	r.book.Add(work.PlanViewActions(r.board, r.rel, demoSignals, func(_ context.Context, project string) map[string]bool {
		return map[string]bool{"OVERSIRE-426": project == "OVERSIRE"}
	})...)

	for _, tc := range []struct{ project, want string }{
		{"OVERSIRE", `{"start":"2026-11-18","end":"2026-11-27","relations":{"loaded":21,"total":21,"failed":0},
			"items":{
				"OVERSIRE-316":{"state":"done","slack":null,"start":null,"critical":false},
				"OVERSIRE-421":{"state":"input","started":true,"start":"2026-11-16","end":"2026-11-18","slack":6,"dependents":["OVERSIRE-426","OVERSIRE-437"]},
				"OVERSIRE-426":{"state":"waits","planning":true,"blockers":["OVERSIRE-421"],"dependents":["OVERSIRE-429"],"external":[]},
				"OVERSIRE-429":{"noSpec":false,"state":"waits","planning":false},
				"OVERSIRE-431":{"critical":true,"slack":0,"days":2,"epic":"cs","external":["OPS-50"]},
				"OVERSIRE-433":{"blockers":["OVERSIRE-432","OVERSIRE-431"]},
				"OVERSIRE-480":{"state":"nospec","noSpec":true}},
			"epics":{"rd":{"name":"Review desk","done":6,"total":10,"due":"2026-11-16","late":5},"pl":{"late":0,"due":null}},
			"into":{"OVERSIRE-433":["OVERSIRE-432"]},
			"external":[{"key":"OPS-50","project":"OPS","title":"Item OPS-50","state":"Todo"}]}`},
		{"OPS", `{"items":{
				"OPS-20":{"state":"waits","blockers":["OPS-21"],"external":["SLING-9","OPS-97","OVERSIRE-431"]},
				"OPS-50":{"dependents":["OVERSIRE-431"],"external":[]}},
			"external":[{"key":"OPS-97","project":"OPS"},{"key":"OVERSIRE-431","project":"OVERSIRE","state":"Todo"},
				{"key":"SLING-9","project":"SLING","title":"","state":""}]}`},
	} {
		t.Run(tc.project, func(t *testing.T) {
			r.t = t
			res, _ := r.call("project.plan", `{"project":"`+tc.project+`"}`)
			var view work.ProjectPlan
			if res.Status != app.AppCallOK {
				t.Fatal(res.Summary)
			}
			if err := app.Decode(res.Data, &view); err != nil {
				t.Fatal(err)
			}
			// By key, so that a row of the table names only what it tests.
			items, epics, into := map[string]work.PlanItem{}, map[string]work.PlanEpic{}, map[string][]string{}
			for _, i := range view.Items {
				items[i.Key] = i
			}
			for _, e := range view.Epics {
				epics[e.ID] = e
			}
			for _, l := range view.Edges {
				into[l.To] = append(into[l.To], l.From)
			}
			raw, err := json.Marshal(map[string]any{"start": view.Start, "end": view.End, "relations": view.Relations,
				"items": items, "epics": epics, "into": into, "external": view.External})
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if !holds(want, got) {
				t.Errorf("data %s", raw)
			}
		})
	}
}
