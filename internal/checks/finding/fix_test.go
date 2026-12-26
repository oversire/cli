package finding

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
)

type settingsRows struct{}

func (settingsRows) Add(context.Context, event.Draft) {}

// TestFix makes the item of a finding and starts its fix through the action table.
func TestFix(t *testing.T) {
	var id string
	for _, tc := range []struct {
		name     string
		linked   []string // the projects that link the repo
		args     []string // the calls, without the id
		startErr error
		noBook   bool
		want     []string // a part of each answer
		state    checks.VerifyFindingState
		item     string
		run      string
		made     int
	}{
		{name: "session", linked: []string{"APP"}, args: []string{``}, want: []string{"APP-1 · Fix runbook started"},
			state: checks.FindingInProgress, item: "APP-1", run: "r1", made: 1},
		{name: "item only", linked: []string{"APP"}, args: []string{`,"mode":"item"`}, want: []string{"APP-1 made"},
			state: checks.FindingOpen, item: "APP-1", made: 1},
		{name: "no Fix runbook", linked: []string{"APP"}, noBook: true, args: []string{``}, want: []string{"There is no Fix runbook."},
			state: checks.FindingNew},
		{name: "item only with no Fix runbook", linked: []string{"APP"}, noBook: true, args: []string{`,"mode":"item"`},
			want: []string{"APP-1 made"}, state: checks.FindingOpen, item: "APP-1", made: 1},
		{name: "no project", args: []string{``}, want: []string{"No project links acme/app. Choose a project."}, state: checks.FindingNew},
		{name: "two projects", linked: []string{"APP", "OPS"}, args: []string{``, `,"project":"OPS"`},
			want:  []string{"No project links acme/app. Choose a project.", "OPS-1 · Fix runbook started"},
			state: checks.FindingInProgress, item: "OPS-1", run: "r1", made: 1},
		{name: "a start that fails keeps the link, a second try makes no second item", linked: []string{"APP"},
			startErr: errors.New("mini is offline."), args: []string{``, ``, `,"mode":"item"`},
			want: []string{"APP-1 has the finding. The Fix runbook did not start: mini is offline.",
				"APP-1 has the finding. The Fix runbook did not start: mini is offline.", "APP-1 is the item of this finding already."},
			state: checks.FindingOpen, item: "APP-1", made: 1},
		{name: "a bad mode", args: []string{`,"mode":"now"`}, want: []string{"The mode must be session or item."}, state: checks.FindingNew},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, st, _, ev := newRunner(t, &fixedInput{runs: slowRuns()}, NewNoTimeout())
			if _, err := runner.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
			page, err := st.List(Query{})
			if err != nil || len(page.Findings) != 1 {
				t.Fatalf("%v %v", page.Findings, err)
			}
			id = page.Findings[0].ID
			set, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: settingsRows{}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = set.Edit(t.Context(), server.Who{Type: event.ActorHuman}, settings.Projects, func(v map[string]any) error {
				projects := map[string]any{}
				for _, p := range tc.linked {
					projects[p] = map[string]any{"github": []string{"acme/app"}}
				}
				v["settings"] = projects
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			var made []string
			x := NewFixer(FixOptions{Findings: NewRoutes(st, runner, nil, ev, nil), Settings: set,
				Runbook: func(string) error {
					if tc.noBook {
						return errors.New("There is no runbook fix.")
					}
					return nil
				},
				Review: func(context.Context, server.Who, string) string { return "- Review: in OverSire." },
				Create: func(_ context.Context, _ server.Who, project, title, body string, labels []string) (string, error) {
					made = append(made, project)
					for _, part := range []string{"Fix CI waste: ", "acme/app", "- Detector: No timeout", "## Task", "- Review: in OverSire.", id} {
						if !strings.Contains(title+body, part) {
							t.Errorf("no %q in:\n%s\n%s", part, title, body)
						}
					}
					return project + "-1", nil
				},
				Start: func(context.Context, server.Who, string, string) (string, error) { return "r1", tc.startErr },
			})
			book := action.NewBook(action.Options{Machine: "mbp"})
			book.Add(x.Actions()...)
			for i, args := range tc.args {
				got := ""
				a, err := book.Run(t.Context(), "finding.fix", action.Call{Who: server.Who{Type: event.ActorHuman},
					Args: json.RawMessage(`{"id":"` + id + `"` + args + `}`)})
				if got = a.Summary; err != nil {
					got = err.Error()
				}
				if !strings.Contains(got, tc.want[i]) {
					t.Errorf("call %d: %q, want %q", i, got, tc.want[i])
				}
			}
			f, _, err := st.Get(id)
			if err != nil || f.State != tc.state || f.Item != tc.item || f.Run != tc.run || len(made) != tc.made {
				t.Errorf("state %s item %q run %q made %v", f.State, f.Item, f.Run, made)
			}
		})
	}
}
