package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/checks/checkstest"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/vendors"
)

// opsCI is the fake CI as GitHub Actions. It records each write. A write waits for hold, then gives fail one time.
type opsCI struct {
	*checkstest.FakeCI
	mu   sync.Mutex
	sent []string
	fail error
	hold chan struct{}
}

func (c *opsCI) ID() string { return "github-actions" }

func (c *opsCI) write(format string, a ...any) error {
	c.mu.Lock()
	c.sent = append(c.sent, fmt.Sprintf(format, a...))
	hold, err := c.hold, c.fail
	c.fail = nil
	c.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return err
}

func (c *opsCI) Perform(ctx context.Context, r checks.RunRef, a checks.RunAction) error {
	if err := c.write("%s %s", a, r.ID); err != nil {
		return err
	}
	return c.FakeCI.Perform(ctx, r, a)
}

func (c *opsCI) RerunJob(ctx context.Context, j checks.JobRef) error {
	if err := c.write("rerunJob %s", j.ID); err != nil {
		return err
	}
	return c.FakeCI.RerunJob(ctx, j)
}

func (c *opsCI) Dispatch(ctx context.Context, r vendors.RepoRef, workflow, ref string, inputs map[string]string) (*checks.RunRef, error) {
	call := "dispatch " + workflow + " " + ref
	for _, k := range slices.Sorted(maps.Keys(inputs)) {
		call += " " + k + "=" + inputs[k]
	}
	if err := c.write("%s", call); err != nil {
		return nil, err
	}
	return c.FakeCI.Dispatch(ctx, r, workflow, ref, inputs)
}

func (c *opsCI) ApproveGates(ctx context.Context, r checks.RunRef, ids []string, comment string) error {
	if err := c.write("approve %s %s %s", r.ID, strings.Join(ids, ","), comment); err != nil {
		return err
	}
	return c.FakeCI.ApproveGates(ctx, r, ids, comment)
}

type opsRig struct {
	*ciEnv
	ci              *opsCI
	read            *ciReader
	acts            ciTable
	ignored         fleet.Collection[checks.IgnoredFailure]
	cancel, approve bool
	rows            []event.Draft
	marks           []vendors.VendorMark
}

func newOpsRig(t *testing.T) *opsRig {
	t.Helper()
	r := &opsRig{ciEnv: newCIEnv(t), ci: &opsCI{FakeCI: checkstest.NewFakeCI()}, read: &ciReader{active: true}, cancel: true}
	runs, err := r.ci.Runs(context.Background(), checks.RunQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range runs {
		runs[i].CreatedAt, runs[i].StartedAt, runs[i].UpdatedAt = checkstest.TS(-time.Minute), checkstest.TS(-time.Minute), checkstest.TS(0)
	}
	repo := func(name string) checks.CIRepoState {
		return checks.CIRepoState{Repo: name, CI: "GitHub Actions", Capabilities: []string{"logs"}}
	}
	r.put(checkstest.Doc("ciState", "home", checks.CIStateDoc{AsOf: ciT0, Source: checks.CISourcePoll,
		Repos: []checks.CIRepoState{repo("fake/app"), repo("other/app")}}), checkstest.RunsDoc("fake/app", runs...))
	oplog := ciStore(t, r.clk)
	r.ignored = fleet.NewCollection[checks.IgnoredFailure](oplog, "ignored-failures", func() string { return "mbp" })
	ops := ci.NewOps(ci.OpsOptions{
		Provider: func(_ context.Context, repo string) (checks.CIProvider, error) {
			if repo != "fake/app" {
				return nil, errors.New("none")
			}
			return r.ci, nil
		},
		Rights: func() (bool, bool) { return r.cancel, r.approve },
		Events: r,
		Refresh: func(_ context.Context, _ string, marks []vendors.VendorMark) error {
			r.marks = append(r.marks, marks...)
			return nil
		},
		ItemOf: func(_ string, run checks.CIRun) string { return "APP-" + run.ID },
		Index:  r.x, Read: r.read, Ignored: r.ignored, Outputs: oplog, Now: r.clk.now,
	})
	r.acts = server.NewCIOps(ops, func(data any) any { return data }).Actions()
	return r
}

// Add is the Events of the ops.
func (r *opsRig) Add(_ context.Context, d event.Draft) { r.rows = append(r.rows, d) }

// call runs an action as the CLI on the home does.
func (r *opsRig) call(id, args, agent string) ci.CallResult {
	r.t.Helper()
	res, err := r.acts.Command(context.Background(), event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}, id, agent, json.RawMessage(args))
	if err != nil {
		r.t.Fatalf("%s: %v", id, err)
	}
	return res
}

// ciTable runs the CI actions as the action table of the daemon does.
type ciTable []server.Action

func (b ciTable) run(who event.Actor, id string, args json.RawMessage) (server.Answer, error) {
	i := slices.IndexFunc(b, func(a server.Action) bool { return a.ID == id })
	if i < 0 {
		return server.Answer{}, errors.New("no such action: " + id)
	}
	return b[i].Run(context.Background(), server.Call{Who: who, Args: args})
}

// Command is the Calls of the daemon on the table. An agent takes the place of who.
func (b ciTable) Command(_ context.Context, who event.Actor, id, agent string, args json.RawMessage) (ci.CallResult, error) {
	if agent != "" {
		who.Type, who.Name = event.ActorAgent, agent
	}
	a, err := b.run(who, id, args)
	res := ci.CallResult{OK: err == nil, NotAllowed: server.Refused(err), Summary: a.Summary}
	if err != nil {
		res.Summary = err.Error()
	}
	if a.Data != nil {
		res.Data, err = json.Marshal(a.Data)
	} else {
		err = nil
	}
	return res, err
}

func callStatus(r ci.CallResult) string {
	switch {
	case r.OK:
		return "ok"
	case r.NotAllowed:
		return "notAllowed"
	}
	return "failed"
}

type opsStep struct {
	before          func(r *opsRig)
	id, args, agent string
	status          string
	want            string // the summary
	run             string // the run of the data, with its URL
}

func TestOps(t *testing.T) {
	const ok, no, bad = "ok", "notAllowed", "failed"
	on := func(run string) string { return `{"repo":"fake/app","run":"` + run + `"}` }
	dispatch := `{"repo":"fake/app","workflow":"ci.yml","ref":"main","inputs":{"n":1000000}}`
	after := func(d time.Duration) func(*opsRig) { return func(r *opsRig) { r.clk.add(d) } }
	fail := func(err error) func(*opsRig) { return func(r *opsRig) { r.ci.fail = err } }
	// queue and end change the run at the vendor, with no action.
	queue := func(r *opsRig) {
		_ = r.ci.FakeCI.RerunJob(context.Background(), checks.JobRef{Run: checks.RunRef{ID: "4"}})
	}
	many := map[string]any{}
	for i := range 26 {
		many["k"+strconv.Itoa(i)] = "v"
	}
	tooMany, _ := json.Marshal(map[string]any{"repo": "fake/app", "workflow": "CI", "ref": "main", "inputs": many})
	for _, c := range []struct {
		name  string
		steps []opsStep
		sent  []string // the vendor writes
		rows  []string // the ids of the event rows
		marks []int    // the attempts of the run marks
	}{
		{"a rerun and the double click", []opsStep{
			{id: "ci.rerun", args: on("4"), status: ok, want: "Run 4 runs again.", run: "4"},
			{before: after(59 * time.Second), id: "ci.rerun", args: on("4"), status: ok, want: "Run 4 was rerun a moment ago. No new rerun.", run: "4"},
			{before: after(2 * time.Second), id: "ci.rerun", args: on("4"), status: ok, want: "Run 4 attempt 2 is already running. No new rerun.", run: "4"},
			{before: func(r *opsRig) {
				_ = r.ci.FakeCI.Perform(context.Background(), checks.RunRef{ID: "4"}, checks.RunCancel)
			},
				id: "ci.rerun", args: on("4"), status: ok, want: "Run 4 runs again.", run: "4"},
		}, []string{"rerun 4", "rerun 4"}, nil, []int{2, 3}},
		{"failed jobs only", []opsStep{
			{id: "ci.rerun", args: `{"repo":"fake/app","run":"1","failedOnly":true}`, status: no, want: "Run 1 has no failed jobs."},
			{id: "ci.rerun", args: `{"repo":"fake/app","run":"4","failedOnly":true}`, status: ok, want: "Run 4 runs again."},
		}, []string{"rerunFailed 4"}, nil, []int{2}},
		{"one job has the key of its run", []opsStep{
			{id: "ci.rerunJob", args: `{"repo":"fake/app","run":"4","job":"4-build"}`, status: ok, want: "Job 4-build runs again."},
			{id: "ci.rerun", args: on("4"), status: ok, want: "Run 4 was rerun a moment ago. No new rerun.", run: "4"},
		}, []string{"rerunJob 4-build"}, nil, []int{2}},
		{"cancel", []opsStep{
			{id: "ci.cancel", args: on("4"), status: ok, want: "Run 4 is finished already. Nothing to cancel.", run: "4"},
			{before: queue, id: "ci.cancel", args: on("4"), status: ok, want: "Run 4 is cancelled.", run: "4"},
		}, []string{"cancel 4"}, []string{"gha:4:2:cancelled"}, nil},
		{"the rights of an agent", []opsStep{
			{before: func(r *opsRig) { r.cancel = false; queue(r) }, id: "ci.cancel", args: on("4"), agent: "claude", status: no,
				want: "Agents may not cancel runs. Turn it on in Settings › Agents › CI."},
			{id: "ci.approve", args: on("4"), agent: "claude", status: no, want: "Agents may not approve deployments. Turn it on in Settings › Agents › CI."},
			{id: "ci.cancel", args: on("4"), status: ok, want: "Run 4 is cancelled."},
			{before: func(r *opsRig) { r.approve = true }, id: "ci.approve", args: on("4"), agent: "claude", status: ok,
				want: "Run 4 is approved for production."},
		}, []string{"cancel 4", "approve 4 g1 Approved by claude via OverSire"}, []string{"gha:4:2:cancelled", "gha:4:2:approved:g1"}, nil},
		{"approve by a person", []opsStep{
			{id: "ci.approve", args: on("1"), status: ok, want: "Run 1 waits for no deployment that you can approve.", run: "1"},
			{id: "ci.approve", args: `{"repo":"fake/app","run":"4","environments":["staging"]}`, status: ok,
				want: "Run 4 waits for no deployment that you can approve."},
			{before: fail(&vendors.Error{Kind: vendors.ErrForbidden}), id: "ci.approve", args: on("4"), status: bad, want: "You are not a reviewer of production."},
			{id: "ci.approve", args: on("4"), status: ok, want: "Run 4 is approved for production.", run: "4"},
		}, []string{"approve 4 g1 Approved from OverSire", "approve 4 g1 Approved from OverSire"}, []string{"gha:4:1:approved:g1"}, nil},
		{"dispatch and the double click", []opsStep{
			{id: "ci.dispatch", args: dispatch, status: ok, want: "Workflow CI is dispatched on main. Run 5.", run: "5"},
			{before: after(29 * time.Second), id: "ci.dispatch", args: dispatch, status: ok,
				want: "Workflow CI was dispatched on main a moment ago. No new dispatch.", run: "5"},
		}, []string{"dispatch ci main n=1000000"}, []string{"gha:dispatch:5"}, nil},
		{"a failed dispatch and a new try", []opsStep{
			{before: fail(vendors.Vendor("422", "boom")), id: "ci.dispatch", args: dispatch, status: bad, want: "boom"},
			{id: "ci.dispatch", args: dispatch, status: ok, want: "Workflow CI is dispatched on main. Run 5."},
		}, []string{"dispatch ci main n=1000000", "dispatch ci main n=1000000"}, []string{"gha:dispatch:5"}, nil},
		{"a bad dispatch", []opsStep{
			{id: "ci.dispatch", args: string(tooMany), status: no, want: "A workflow takes at most 25 inputs. This call has 26."},
			{id: "ci.dispatch", args: `{"repo":"fake/app","workflow":"x","ref":"main"}`, status: no, want: "fake/app has no workflow x. Workflows: CI."},
			{id: "ci.dispatch", args: `{"repo":"fake/app","workflow":"CI","ref":""}`, status: no, want: "Give the repo, the workflow and the ref."},
			{id: "ci.dispatch", args: `{"repo":"fake/app","workflow":"CI","ref":"main","inputs":{"n":[1]}}`, status: no, want: "The input n must be a string."},
		}, nil, nil, nil},
		{"the repo and the CI", []opsStep{
			{id: "ci.rerun", args: `{"repo":"o/x","run":"4"}`, status: no, want: "OverSire does not track o/x. Add the repo in Settings › Code hosts."},
			{id: "ci.rerun", args: `{"repo":"other/app","run":"4"}`, status: no, want: "OverSire has no CI account for other."},
			{id: "ci.rerun", args: `{"repo":"fake/app"}`, status: no, want: "Give the repo and the run id."},
			{before: func(r *opsRig) { r.ci.Caps = nil }, id: "ci.rerun", args: on("4"), status: no, want: "GitHub Actions has no rerun."},
			{id: "ci.cancel", args: on("4"), status: no, want: "GitHub Actions has no cancel."},
		}, nil, nil, nil},
		{"a vendor error gives the hint of the adapter", []opsStep{
			{before: func(r *opsRig) {
				queue(r)
				r.ci.fail = &vendors.Error{Kind: vendors.ErrUnauthorized, Message: "Not authenticated. Run: gh auth login"}
			}, id: "ci.cancel", args: on("4"), status: bad, want: "Not authenticated. Run: gh auth login"},
		}, []string{"cancel 4"}, nil, nil},
		// A read must not go to the app while the daemon does not read: that member call comes back to the action.
		{"no read while the daemon does not read", []opsStep{
			{before: func(r *opsRig) { r.read.active = false }, id: "ci.log", args: `{"repo":"fake/app","jobId":"4-build"}`, status: no,
				want: "The daemon does not read the CI now. Try again in a minute."},
			{id: "ci.jobs", args: `{"repo":"fake/app","runId":"4"}`, status: no, want: "The daemon does not read the CI now. Try again in a minute."},
			{id: "ci.refresh", args: `{"repo":"fake/app"}`, status: no, want: "The daemon does not read the CI now. Try again in a minute."},
		}, nil, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOpsRig(t)
			for i, s := range c.steps {
				if s.before != nil {
					s.before(r)
				}
				res := r.call(s.id, s.args, s.agent)
				if callStatus(res) != s.status || res.Summary != s.want {
					t.Fatalf("step %d %s: %s %q, want %s %q", i, s.id, callStatus(res), res.Summary, s.status, s.want)
				}
				if s.run != "" {
					var d checks.CIActionResult
					if err := json.Unmarshal(res.Data, &d); err != nil || d.Run == nil || d.Run.ID != s.run || d.URL == "" {
						t.Fatalf("step %d: data %s, want run %s with a URL", i, res.Data, s.run)
					}
				}
			}
			var rows []string
			for _, row := range r.rows {
				rows = append(rows, row.ID)
			}
			var marks []int
			for _, m := range r.marks {
				if m.Kind != "run" || m.ID != "4" || m.ActorType != event.ActorHuman {
					t.Errorf("mark %+v", m)
				}
				marks = append(marks, m.Attempt)
			}
			if !slices.Equal(r.ci.sent, c.sent) || !slices.Equal(rows, c.rows) || !slices.Equal(marks, c.marks) {
				t.Errorf("sent %q, want %q\nrows %q, want %q\nmarks %v, want %v", r.ci.sent, c.sent, rows, c.rows, marks, c.marks)
			}
		})
	}

	t.Run("the row of a dispatch has only the names of the inputs", func(t *testing.T) {
		r := newOpsRig(t)
		r.call("ci.dispatch", dispatch, "claude")
		if len(r.rows) != 1 {
			t.Fatalf("rows %v", r.rows)
		}
		d := r.rows[0]
		if d.Kind != "ci.dispatched" || d.Item != "APP-5" || d.ActorType != event.ActorAgent || d.Actor != "claude" || d.Summary != "app CI #5 dispatched on main" ||
			!strings.Contains(string(d.Payload), `"inputKeys":["n"]`) || strings.Contains(string(d.Payload), "1000000") {
			t.Errorf("row %+v %s", d, d.Payload)
		}
	})

	for _, c := range []struct {
		name, want string
		fail       error
		status     string
	}{
		{"a second rerun waits for the first one", "Run 4 is already rerun. No new rerun.", nil, ok},
		{"a second rerun gets the error of the first one", "boom", vendors.Vendor("500", "boom"), bad},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newOpsRig(t)
			synctest.Test(t, func(t *testing.T) {
				hold := make(chan struct{})
				r.ci.hold, r.ci.fail = hold, c.fail
				var first, second ci.CallResult
				var wg sync.WaitGroup
				wg.Go(func() { first = r.call("ci.rerun", on("4"), "") })
				synctest.Wait()
				wg.Go(func() { second = r.call("ci.rerun", on("4"), "") })
				synctest.Wait()
				close(hold)
				wg.Wait()
				if callStatus(first) != c.status || callStatus(second) != c.status || second.Summary != c.want || len(r.ci.sent) != 1 {
					t.Errorf("first %+v\nsecond %+v\nsent %q", first, second, r.ci.sent)
				}
			})
		})
	}

	t.Run("the typed route with no app", func(t *testing.T) {
		r := newOpsRig(t)
		desk := ci.NewDesk(r.x, r.acts, nil, ci.NewLimiter(time.Second, r.clk.now), ciSelf, nil)
		srv := httptest.NewServer(ciMux(server.NewCI(r.x, desk, nil).Routes(server.NewForward(homeIs{machine: "mbp", home: "mbp"}, http.DefaultClient))))
		t.Cleanup(srv.Close)
		resp, err := http.Post(srv.URL+"/v1/ci/runs/4/rerun", "application/json", strings.NewReader(`{"repo":"fake/app"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		var res checks.CIActionResult
		if err := json.Unmarshal(body, &res); err != nil || resp.StatusCode != http.StatusOK || !res.OK || res.Noop ||
			res.Summary != "Run 4 runs again." || res.Run == nil || res.Run.ID != "4" || res.URL == "" {
			t.Errorf("%d %s", resp.StatusCode, body)
		}
	})

	t.Run("run.ignore", func(t *testing.T) {
		r := newOpsRig(t)
		list := func(args string) (d struct {
			Total int
			Runs  []map[string]any
		}) {
			a, err := r.acts.run(event.Actor{}, "run.list", json.RawMessage(args))
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(a.Data)
			if err := json.Unmarshal(b, &d); err != nil {
				t.Fatalf("run.list: %s", b)
			}
			return d
		}
		failing := func() int {
			return list(`{"failed":true}`).Total
		}
		ignore := func(on bool, want string) {
			if res := r.call("run.ignore", fmt.Sprintf(`{"repo":"fake/app","runId":"4","on":%v}`, on), ""); res.Summary != want {
				t.Fatalf("run.ignore %v: %+v, want %q", on, res, want)
			}
		}
		ignore(true, "OverSire ignores the failure of run 4.")
		ignored := slices.ContainsFunc(list(`{"repo":"fake/app"}`).Runs, func(row map[string]any) bool {
			return row["id"] == "4" && row["ignored"] == true
		})
		if failing() != 0 || !ignored {
			t.Fatalf("after on: %d failing, ignored %v", failing(), ignored)
		}
		ignore(false, "Run 4 counts again.")
		if failing() != 1 {
			t.Fatalf("after off: %d failing", failing())
		}
		ignore(true, "OverSire ignores the failure of run 4.")
		next := checkstest.Run("4", "CI", "completed", "failure", checkstest.SHA1, "main")
		next.Attempt = 2
		r.put(checkstest.RunsDoc("fake/app", next))
		if failing() != 1 {
			t.Fatalf("a new attempt: %d failing", failing())
		}
		const maxIgnored = 500
		for i := range maxIgnored - 1 {
			id := "old-" + strconv.Itoa(i)
			if err := r.ignored.Put(id, checks.IgnoredFailure{ID: id, At: ciT0.Add(time.Duration(i-1000) * time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}
		ignore(true, "OverSire ignores the failure of run 4.") // the 501st record
		all, err := r.ignored.All()
		if _, oldest := all["old-0"]; err != nil || len(all) != maxIgnored || oldest || failing() != 0 {
			t.Errorf("%d records, the oldest is there: %v, %v", len(all), oldest, err)
		}
	})
}

// ciStore is a store with the records that the CI reads and writes.
func ciStore(t *testing.T, clk *clock) *fleet.Records {
	t.Helper()
	anyRecord := func(any, string) error { return nil }
	oplog, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), fleet.Shapes{"ignored-failures": anyRecord, "ai-outputs": anyRecord}, clk.now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = oplog.Close() })
	return oplog
}
