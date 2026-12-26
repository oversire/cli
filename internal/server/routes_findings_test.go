package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
)

var findingT0 = time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)

func findingNow() time.Time { return findingT0.AddDate(0, 0, 20) }

// slowRuns is three short runs and one run of 600 min of the workflow Release.
func slowRuns() []ci.HistoryRun {
	var out []ci.HistoryRun
	for i, minutes := range []int{5, 5, 5, 600} {
		start := findingT0.Add(time.Duration(i*10) * time.Minute)
		at, end := start.Format(time.RFC3339), start.Add(time.Duration(minutes)*time.Minute).Format(time.RFC3339)
		out = append(out, ci.HistoryRun{Repo: "acme/app", Run: checks.CIRun{ID: fmt.Sprint(1001 + i), Number: i + 1, Name: "Release",
			WorkflowName: "Release", WorkflowPath: ".github/workflows/release.yml", Status: "completed", Conclusion: "success",
			HeadBranch: "main", HeadSha: fmt.Sprint("sha", i), Event: "push", URL: fmt.Sprint("https://example.test/run/", i+1),
			CreatedAt: at, StartedAt: at, UpdatedAt: end}})
	}
	return out
}

type slowInput struct{}

func (slowInput) Input(_ context.Context, now time.Time) (finding.Input, error) {
	return finding.Input{Now: now, Days: 30, Runs: slowRuns(), Covered: map[string]time.Time{"acme/app": findingT0}}, nil
}

// findingRunner makes a runner of the noTimeout detector on a new store.
func findingRunner(t *testing.T, events finding.Events, notify func(checks.VerifyFinding)) (*finding.Runner, *finding.Store) {
	t.Helper()
	st, err := finding.OpenStore(filepath.Join(t.TempDir(), "findings.db"), findingNow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return finding.NewRunner(st, []finding.Detector{finding.NewNoTimeout()}, slowInput{}, events, notify, findingNow), st
}

type findingRig struct {
	url  string
	st   *finding.Store
	ev   *approvalEvents
	told []checks.VerifyFinding
}

// serveFindings mounts the routes behind a Forward. An empty base makes this daemon home.
func serveFindings(t *testing.T, base string) *findingRig {
	t.Helper()
	rg := &findingRig{ev: &approvalEvents{}}
	runner, st := findingRunner(t, rg.ev, func(f checks.VerifyFinding) { rg.told = append(rg.told, f) })
	rg.st = st
	mux := http.NewServeMux()
	fwd := server.NewForward(homeIs{machine: "mba", home: "mbp", base: base, token: "tok"}, &http.Client{Timeout: 5 * time.Second})
	for _, r := range server.NewFindingRoutes(st, runner, nil).Routes(fwd) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	rg.url = hs.URL
	return rg
}

func (r *findingRig) do(t *testing.T, method, path, body string, hdr ...string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, r.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func decodeFinding(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
}

func TestFindingsRoutesListGetState(t *testing.T) {
	rg := serveFindings(t, "")
	code, b := rg.do(t, "POST", "/v1/verify/findings/run", "")
	var rep finding.Report
	decodeFinding(t, b, &rep)
	if code != 200 || rep.Opened != 1 {
		t.Fatalf("run: %d %s", code, b)
	}
	code, b = rg.do(t, "GET", "/v1/verify/findings?state=new,open&repo=acme/app", "")
	var page checks.VerifyFindingsPage
	decodeFinding(t, b, &page)
	if code != 200 || len(page.Findings) != 1 || page.LastRun == nil || page.Counts[checks.FindingNew] != 1 {
		t.Fatalf("list: %d %s", code, b)
	}
	id := page.Findings[0].ID
	if code, _ = rg.do(t, "GET", "/v1/verify/findings?limit=x", ""); code != 400 {
		t.Fatalf("bad limit: %d", code)
	}
	if code, b = rg.do(t, "GET", "/v1/verify/findings/"+id, ""); code != 200 || !strings.Contains(string(b), id) {
		t.Fatalf("get: %d %s", code, b)
	}
	if code, _ = rg.do(t, "GET", "/v1/verify/findings/vf_none", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	code, b = rg.do(t, "POST", "/v1/verify/findings/"+id+"/state", `{"state":"ignored","reason":"known"}`)
	var f checks.VerifyFinding
	decodeFinding(t, b, &f)
	if code != 200 || f.State != checks.FindingIgnored || f.ChangedBy != checks.ByHuman || len(rg.told) != 2 {
		t.Fatalf("ignore: %d %s", code, b)
	}
	last := rg.ev.got[len(rg.ev.got)-1]
	if last.Kind != checks.KindVerifyFindingChanged || last.ActorType != event.ActorHuman {
		t.Fatalf("event %+v", last)
	}
	code, b = rg.do(t, "POST", "/v1/verify/findings/"+id+"/state?by=agent", `{"state":"inProgress","item":"OVERSIRE-5"}`)
	decodeFinding(t, b, &f)
	if code != 200 || f.ChangedBy != checks.ByAgent || f.Item != "OVERSIRE-5" || rg.ev.got[len(rg.ev.got)-1].ActorType != event.ActorAgent {
		t.Fatalf("agent: %d %s", code, b)
	}
}

func TestFindingsRoutesRefuseBadChanges(t *testing.T) {
	rg := serveFindings(t, "")
	rg.do(t, "POST", "/v1/verify/findings/run", "")
	page, _ := rg.st.List(finding.Query{})
	path := "/v1/verify/findings/" + page.Findings[0].ID + "/state"
	n := len(rg.ev.got)
	for name, body := range map[string]string{"fixed": `{"state":"fixed"}`, "no reason": `{"state":"ignored"}`, "unknown": `{"state":"x"}`, "json": `{`} {
		if code, b := rg.do(t, "POST", path, body); code != 400 {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	if code, _ := rg.do(t, "POST", "/v1/verify/findings/vf_none/state", `{"state":"open"}`); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if len(rg.ev.got) != n {
		t.Fatal("a refused change wrote an event")
	}
}

func TestFindingsRoutesForwardToHome(t *testing.T) {
	home := serveFindings(t, "")
	home.do(t, "POST", "/v1/verify/findings/run", "")
	member := serveFindings(t, home.url)
	code, b := member.do(t, "GET", "/v1/verify/findings", "")
	var page checks.VerifyFindingsPage
	decodeFinding(t, b, &page)
	if code != 200 || len(page.Findings) != 1 {
		t.Fatalf("list: %d %s", code, b)
	}
	if p, _ := member.st.List(finding.Query{}); len(p.Findings) != 0 {
		t.Fatal("the member read its own store")
	}
	code, _ = member.do(t, "POST", "/v1/verify/findings/"+page.Findings[0].ID+"/state", `{"state":"open"}`)
	if got, _, _ := home.st.Get(page.Findings[0].ID); code != 200 || got.State != checks.FindingOpen {
		t.Fatalf("state: %d %s", code, got.State)
	}
	if len(member.ev.got) != 0 {
		t.Fatal("the member wrote an event")
	}
}

func TestFindingsAIRoute(t *testing.T) {
	rg := serveFindings(t, "")
	rg.do(t, "POST", "/v1/verify/findings/run", "")
	page, _ := rg.st.List(finding.Query{})
	id := page.Findings[0].ID
	rows, told := len(rg.ev.got), len(rg.told)
	body := `{"week":"2026-W50","at":"2026-12-07T09:05:00Z","model":"m","findings":[{"id":"` + id + `","rank":1,"why":"w","fix":"workOrder","fixShape":"timeout"},` +
		`{"id":"vf_none","rank":2,"why":"x","fix":"item"}],"note":{"text":"a\nb","period":{"since":"2026-11-30T00:00:00Z","until":"2026-12-07T00:00:00Z"}}}`
	code, b := rg.do(t, "POST", "/v1/verify/findings/ai", body)
	if code != 200 || strings.TrimSpace(string(b)) != `{"updated":1}` {
		t.Fatalf("ai: %d %s", code, b)
	}
	if len(rg.told) != told+1 || rg.told[told].Rank != 1 || len(rg.ev.got) != rows {
		t.Fatalf("told %d rows %d", len(rg.told)-told, len(rg.ev.got)-rows)
	}
	for name, bad := range map[string]string{"fix": strings.Replace(body, `"workOrder"`, `"patch"`, 1), "json": `{`, "week": strings.Replace(body, "2026-W50", "W50", 1)} {
		if code, b := rg.do(t, "POST", "/v1/verify/findings/ai", bad); code != 400 {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	code, b = rg.do(t, "GET", "/v1/verify/note", "")
	var n checks.VerifyNote
	decodeFinding(t, b, &n)
	if code != 200 || n.Week != "2026-W50" || n.Text != "a\nb" || n.Since == nil {
		t.Fatalf("note: %d %s", code, b)
	}
}

func TestVerifyNoteRoute404WhenEmpty(t *testing.T) {
	rg := serveFindings(t, "")
	if code, b := rg.do(t, "GET", "/v1/verify/note", ""); code != 404 || !strings.Contains(string(b), "no note") {
		t.Fatalf("got %d %s", code, b)
	}
}

// TestFindingFix makes the item of a finding and starts its fix through the action table.
func TestFindingFix(t *testing.T) {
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
			runner, st := findingRunner(t, &approvalEvents{}, nil)
			if _, err := runner.Once(t.Context()); err != nil {
				t.Fatal(err)
			}
			page, err := st.List(finding.Query{})
			if err != nil || len(page.Findings) != 1 {
				t.Fatalf("%v %v", page.Findings, err)
			}
			id = page.Findings[0].ID
			set, err := settings.Open(settings.Options{Path: filepath.Join(t.TempDir(), "settings.json"), Machine: "mbp", Rows: &rows{}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = set.Edit(t.Context(), event.Actor{Type: event.ActorHuman}, settings.Projects, func(v map[string]any) error {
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
			x := finding.NewFixer(finding.FixOptions{Findings: runner, Settings: set,
				Runbook: func(string) error {
					if tc.noBook {
						return errors.New("There is no runbook fix.")
					}
					return nil
				},
				Review: func(context.Context, event.Actor, string) string { return "- Review: in OverSire." },
				Create: func(_ context.Context, _ event.Actor, project, title, body string, labels []string) (string, error) {
					made = append(made, project)
					for _, part := range []string{"Fix CI waste: ", "acme/app", "- Detector: No timeout", "## Task", "- Review: in OverSire.", id} {
						if !strings.Contains(title+body, part) {
							t.Errorf("no %q in:\n%s\n%s", part, title, body)
						}
					}
					return project + "-1", nil
				},
				Start: func(context.Context, event.Actor, string, string) (string, error) { return "r1", tc.startErr },
			})
			table := ciTable(server.NewFindingRoutes(st, runner, x).Actions())
			for i, args := range tc.args {
				got := ""
				a, err := table.run(event.Actor{Type: event.ActorHuman}, "finding.fix", json.RawMessage(`{"id":"`+id+`"`+args+`}`))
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
