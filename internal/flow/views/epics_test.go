package views_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/core/app"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	sessionbook "github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	vendorbook "github.com/oversire/cli/internal/vendors"
)

// relTracker is a tracker whose relations the test sets. It records who asked for each key.
type relTracker struct {
	*adaptertest.FakeTracker
	mu    sync.Mutex
	by    map[string][]string // key → the keys that block it
	out   map[string][]string // key → the keys that it blocks
	fail  map[string]bool
	delay time.Duration
	calls []string // "user KEY" or "low KEY"
}

func (t *relTracker) Relations(ctx context.Context, ref sessionbook.ItemRef) ([]source.ItemRelation, error) {
	t.mu.Lock()
	who := "low "
	if vendorbook.IsUser(ctx) {
		who = "user "
	}
	t.calls = append(t.calls, who+ref.Key)
	delay, failed, by, blocks := t.delay, t.fail[ref.Key], t.by[ref.Key], t.out[ref.Key]
	t.mu.Unlock()
	time.Sleep(delay)
	if failed {
		return nil, errors.New("timeout")
	}
	var out []source.ItemRelation
	for _, k := range by {
		out = append(out, source.ItemRelation{Kind: source.RelBlockedBy, Item: sessionbook.ItemRef{Project: ref.Project, ID: k, Key: k}})
	}
	for _, k := range blocks {
		out = append(out, source.ItemRelation{Kind: source.RelBlocks, Item: sessionbook.ItemRef{Project: ref.Project, ID: k, Key: k}})
	}
	return out, nil
}

// asked gives the count of the calls of one kind.
func (t *relTracker) asked(who string) (n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, c := range t.calls {
		if len(c) > len(who) && c[:len(who)+1] == who+" " {
			n++
		}
	}
	return n
}

type planRig struct {
	rig
	tracker *relTracker
	docs    *poll.Book
	board   *work.Board
	rel     *work.Relations
	db      *corestore.DB
}

// newPlanRig loads the projects of the testdata files. now nil is the clock of the test.
func newPlanRig(t *testing.T, now func() time.Time, home func() bool, sig work.Signals, files ...string) *planRig {
	t.Helper()
	dir := t.TempDir()
	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	set, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
	if err != nil {
		t.Fatal(err)
	}
	r := &planRig{tracker: &relTracker{FakeTracker: adaptertest.NewFakeTracker(), by: map[string][]string{}, out: map[string][]string{}, fail: map[string]bool{}},
		db: m}
	r.docs = poll.NewBook(poll.BookConfig{DB: m, Now: now, Changed: func(projects []string) {
		if r.board != nil && len(projects) > 0 {
			r.board.Changed(projects...)
		}
	}})
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: vendors{r.tracker}, Settings: set, Machine: device, Now: now, Home: home})
	r.rel = work.NewRelations(r.board, r.db)
	book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	book.Add(work.NewEpicReads(r.board, r.rel, func() work.Signals { return sig }).Actions()...)
	r.rig = rig{t: t, book: book, settings: set}
	for _, file := range files {
		var data struct {
			Projects  []source.TrackerRead `json:"projects"`
			BlockedBy map[string][]string  `json:"blockedBy"`
		}
		raw, err := os.ReadFile(filepath.Join("testdata", file))
		if err == nil {
			err = json.Unmarshal(raw, &data)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range data.Projects {
			r.put(p)
		}
		for k, v := range data.BlockedBy {
			r.tracker.by[k] = v
		}
	}
	return r
}

func (r *planRig) put(p source.TrackerRead) {
	r.t.Helper()
	if err := r.docs.PutProject(r.t.Context(), p, nil); err != nil {
		r.t.Fatal(err)
	}
}

// closeEpic reads the project of the epic again with the epic done.
func (r *planRig) closeEpic(id string) {
	r.t.Helper()
	refs, err := r.docs.ProjectRefs()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, ref := range refs {
		p, _ := r.docs.Project(ref)
		for n := range p.Epics {
			if p.Epics[n].ID == id {
				p.Epics[n].State = source.EpicDone
				r.put(p)
			}
		}
	}
}

// loadRelations reads the relations of all items of the testdata files.
func (r *planRig) loadRelations() {
	r.t.Helper()
	keys := []string{}
	for n := 1; n <= 99; n++ {
		keys = append(keys, fmt.Sprintf("OPS-%d", n))
	}
	for n := 300; n <= 499; n++ {
		keys = append(keys, fmt.Sprintf("OVERSIRE-%d", n))
	}
	// One call reads at most 20 keys.
	for range 3 {
		if err := r.rel.Load(r.t.Context(), keys); err != nil {
			r.t.Fatal(err)
		}
	}
}

// demoSignals are the signals of the demo plan: 421 waits for an answer, 425 and 460 are in work.
func demoSignals() work.Signals {
	return work.SignalsOf([]sessionbook.DaemonSession{
		{ID: "s1", Key: "work:OVERSIRE-425", State: sessionbook.PhaseWorking},
		{ID: "s2", Key: "runbook:r1:ship", Cwd: "/src/.wt/oversire-460/cli", State: sessionbook.PhaseStarting},
		{ID: "s3", Key: "plan:OVERSIRE-421+OVERSIRE-999", State: sessionbook.PhaseDone},
		{ID: "s4", Key: "refine:OVERSIRE-431", State: sessionbook.PhaseWorking},
		{ID: "s5", Key: "enhance:OVERSIRE-440", State: sessionbook.PhaseWaiting},
		{ID: "s6", Key: "work:OVERSIRE-450", State: sessionbook.PhaseWaiting},
		{ID: "s7", Key: "work:OVERSIRE-450", State: sessionbook.PhaseWorking},
	}, []sessionbook.DaemonQuestion{{ID: "q1", Session: "s3"}})
}

func TestEpicReads(t *testing.T) {
	today := func() time.Time { return time.Date(2026, 11, 18, 12, 0, 0, 0, time.Local) }
	all := newPlanRig(t, today, nil, demoSignals(), "plan_demo.json", "plan_cases.json")
	all.loadRelations()
	for _, tc := range []struct {
		name, id, args string
		status         app.AppCallStatus
		summary        string
		data           string // the fields that the data has
		fresh          bool   // no relation is loaded yet
		closed         string // the epic that is done before the call
	}{
		{name: "list of a project", id: "epic.list", args: `{"project":"oversire"}`, summary: "9 epics.", data: `[
			{"project":"OVERSIRE","id":"rd","shortId":"rd","title":"Review desk","state":"active","progress":"6 of 10 done","next":[],"lateDays":2},
			{"id":"cs","progress":"2 of 5 done","next":["OVERSIRE-431"]},{"id":"rb","next":[]},
			{"id":"ep","progress":"11 of 11 done","readyToClose":true},{"id":"mc","state":"planned","next":[]},
			{"id":"c2","next":["OVERSIRE-440"]},{"id":"pl"},{"id":"ln","next":["OVERSIRE-450"]},{"id":"gl","next":["OVERSIRE-480"]}]`},
		{name: "list of all projects", id: "epic.list", args: `{}`, summary: "16 epics."},
		{name: "show a late epic", id: "epic.show", args: `{"epic":"review DESK"}`,
			summary: "Review desk: 6 of 10 done. 5 days late. Next: Keyboard review.",
			data: `{"project":"OVERSIRE","id":"rd","lateDays":2,"startDate":"2026-11-02","targetDate":"2026-11-16","next":"OVERSIRE-426",
				"progress":{"done":6,"total":10,"open":4,"started":2,"readyToClose":false},
				"relations":{"loaded":21,"total":21,"failed":0},
				"forecast":{"start":"2026-11-02","end":"2026-11-21","lateBy":5},
				"done":["OVERSIRE-316","OVERSIRE-317","OVERSIRE-318","OVERSIRE-319","OVERSIRE-320","OVERSIRE-321"],
				"steps":[
					{"number":7,"key":"OVERSIRE-421","title":"Approval checks","state":"input","start":"2026-11-16","end":"2026-11-18","slack":6,"critical":false},
					{"number":8,"key":"OVERSIRE-425","state":"working","slack":9},
					{"number":9,"key":"OVERSIRE-426","state":"waits","waitsOnStep":7,"start":"2026-11-19","end":"2026-11-20"},
					{"number":10,"key":"OVERSIRE-429","state":"waits","waitsOnStep":9}]}`},
		{name: "show the links of done items", id: "epic.show", args: `{"epic":"rd"}`,
			data: `{"next":"OVERSIRE-426","forecast":{"start":"2026-11-02","end":"2026-11-21","lateBy":5},
				"steps":[{"key":"OVERSIRE-421","start":"2026-11-16"},{"key":"OVERSIRE-425"},{"key":"OVERSIRE-426"},{"key":"OVERSIRE-429"}],
				"links":[{"from":"OVERSIRE-316","to":"OVERSIRE-321"},{"from":"OVERSIRE-321","to":"OVERSIRE-421"},
					{"from":"OVERSIRE-421","to":"OVERSIRE-426"},{"from":"OVERSIRE-426","to":"OVERSIRE-429"}]}`},
		{name: "show a closed epic", id: "epic.show", args: `{"epic":"cs"}`, closed: "cs",
			data: `{"state":"done","steps":[],
				"members":[{"key":"OVERSIRE-300","state":"done"},{"key":"OVERSIRE-301","state":"done"},{"key":"OVERSIRE-431","state":"ready"},
					{"key":"OVERSIRE-432","state":"waits"},{"key":"OVERSIRE-433","state":"waits"}],
				"links":[{"from":"OVERSIRE-431","to":"OVERSIRE-432"},{"from":"OVERSIRE-432","to":"OVERSIRE-433"}]}`},
		{name: "plan of a project", id: "epic.plan", args: `{"project":"OVERSIRE"}`,
			summary: "OVERSIRE: 9 open epics, 21 open steps, the work ends Nov 27.",
			data: `{"project":"OVERSIRE","end":"2026-11-27",
				"critical":["OVERSIRE-431","OVERSIRE-440","OVERSIRE-432","OVERSIRE-435","OVERSIRE-436"]}`},
		{name: "plan of one epic", id: "epic.plan", args: `{"epic":"cs"}`, summary: "Cloud store: 3 open steps, the work ends Nov 24.",
			data: `{"critical":["OVERSIRE-431","OVERSIRE-432"],"epics":[{"id":"cs","shortId":"cs","title":"Cloud store",
				"forecast":{"start":"2026-11-02","end":"2026-11-24","lateBy":-17},
				"steps":[{"key":"OVERSIRE-431","state":"ready"},{"key":"OVERSIRE-432","waitsOn":["OVERSIRE-431","OVERSIRE-440"]},{"key":"OVERSIRE-433"}]}]}`},
		{name: "scope of an epic", id: "epic.scope", args: `{"epic":"rd"}`, summary: "Review desk: 4 leaf tickets, 2 with a blocker.",
			data: `{"kind":"epic","epic":"rd","shortId":"rd","title":"Review desk","parents":[],
				"leaves":[{"key":"OVERSIRE-421"},{"key":"OVERSIRE-425"},{"key":"OVERSIRE-426","blockers":["OVERSIRE-421"],"external":[]},{"key":"OVERSIRE-429"}]}`},
		{name: "relations that did not load", id: "epic.plan", args: `{"project":"OVERSIRE"}`, fresh: true,
			summary: "OVERSIRE: 9 open epics, 21 open steps, the work ends Nov 27. Relations 20 of 21 loaded: the order can change.",
			data:    `{"relations":{"loaded":20,"total":21,"failed":0}}`},
		{name: "chain", id: "epic.show", args: `{"epic":"Chain"}`, summary: "Chain: 0 of 4 done. 8 days late. Next: Item OPS-1.",
			data: `{"steps":[{"key":"OPS-1","start":"2026-11-18","end":"2026-11-18","critical":true},{"key":"OPS-4","critical":false},
				{"key":"OPS-2","waitsOnStep":1,"start":"2026-11-19","end":"2026-11-20"},{"key":"OPS-3","waitsOnStep":3,"end":"2026-11-28"}]}`},
		{name: "next by priority", id: "epic.list", args: `{"project":"OPS"}`, summary: "7 epics.",
			data: `[{"title":"Chain","next":["OPS-4","OPS-1"]},{"title":"Loop"},{"title":"Outside","next":[]},
				{"title":"Ready","progress":"1 of 1 done","readyToClose":true},
				{"shortId":"abec97f","progress":"0 of 1 done"},{"shortId":"bbec97f"},{"shortId":"OPS-50"}]`},
		{name: "cycle", id: "epic.plan", args: `{"epic":"Loop"}`,
			data: `{"epics":[{"steps":[{"key":"OPS-11"},{"key":"OPS-10","waitsOn":["OPS-11"]}]}]}`},
		{name: "relation to another project", id: "epic.scope", args: `{"epic":"Outside"}`, summary: "Outside: 1 leaf ticket, 1 with a blocker.",
			data: `{"leaves":[{"key":"OPS-20","state":"waits","blockers":[],
				"external":["OPS-21","SLING-9","OPS-97","OVERSIRE-431"],"unknown":["SLING-9"]}]}`},
		{name: "parent item", id: "epic.scope", args: `{"key":"ops-40"}`, summary: "OPS-40 Parent: 2 leaf tickets, 2 with a blocker.",
			data: `{"kind":"parent","project":"OPS","item":"OPS-40","key":"OPS-40","title":"Parent","relations":{"loaded":4,"total":4,"failed":0},
				"parents":[{"key":"OPS-41","title":"Child parent"}],
				"leaves":[{"key":"OPS-43","status":"Todo","parent":"OPS-41","blockers":[],"external":["OPS-45"]},
					{"key":"OPS-42","status":"Backlog","blockers":["OPS-43"],"external":["OPS-1","OPS-45"]}]}`},
		{name: "a key that names an epic", id: "epic.scope", args: `{"key":"ops-50"}`,
			data: `{"kind":"epic","epic":"e-jira","shortId":"OPS-50","item":"OPS-50","leaves":[{"key":"OPS-50"},{"key":"OPS-51"}]}`},
		{name: "one ticket", id: "epic.scope", args: `{"key":"OPS-45"}`, status: app.AppCallNotAllowed,
			summary: "OPS-45 is one ticket. A run of one ticket is a Ship."},
		{name: "scope of nothing", id: "epic.scope", args: `{}`, status: app.AppCallNotAllowed, summary: "Give an epic or the key of a parent item."},
		{name: "scope of two", id: "epic.scope", args: `{"epic":"rd","key":"OPS-40"}`, status: app.AppCallNotAllowed, summary: "Give an epic or a key, not both."},
		{name: "scope of an unknown item", id: "epic.scope", args: `{"key":"ops-77"}`, status: app.AppCallNotAllowed, summary: "OverSire has no loaded item OPS-77."},
		{name: "one start of two ids", id: "epic.show", args: `{"epic":"bec97f"}`, status: app.AppCallNotAllowed,
			summary: "bec97f matches 2 epics: OPS abec97f Twin one, OPS bbec97f Twin two. Give more characters or the project."},
		{name: "one start of two ids in a project", id: "epic.show", args: `{"epic":"bec97f","project":"OPS"}`, status: app.AppCallNotAllowed,
			summary: "bec97f matches 2 epics: OPS abec97f Twin one, OPS bbec97f Twin two. Give more characters."},
		{name: "a longer start", id: "epic.show", args: `{"epic":"bbec97f"}`, data: `{"title":"Twin two"}`},
		{name: "no epic", id: "epic.show", args: `{"epic":"Nope"}`, status: app.AppCallNotAllowed, summary: "No loaded project has an epic Nope."},
		{name: "no epic in the project", id: "epic.plan", args: `{"epic":"Chain","project":"OVERSIRE"}`, status: app.AppCallNotAllowed,
			summary: "OVERSIRE has no epic Chain. It has: rd Review desk, cs Cloud store, rb Runbooks v2, ep Epics, mc Mobile client, " +
				"c2 Contract v2, pl Planner cloud, ln Linear tracker, gl GitLab host."},
		{name: "plan of nothing", id: "epic.plan", args: `{}`, status: app.AppCallNotAllowed, summary: "Give the project or an epic."},
		{name: "unknown project", id: "epic.list", args: `{"project":"NONE"}`, status: app.AppCallNotAllowed, summary: "OverSire has no loaded project NONE."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := all
			if tc.fresh {
				r = newPlanRig(t, today, nil, demoSignals(), "plan_demo.json")
			}
			if tc.closed != "" {
				r = newPlanRig(t, today, nil, demoSignals(), "plan_demo.json")
				r.loadRelations()
				r.closeEpic(tc.closed)
			}
			r.t = t
			res, data := r.call(tc.id, tc.args)
			if res.Status != cmpStatus(tc.status) || tc.summary != "" && res.Summary != tc.summary {
				t.Fatalf("got %s %q", res.Status, res.Summary)
			}
			if res.Status == app.AppCallOK {
				// The data is that of the contract type, with no other field.
				into := map[string]any{"epic.list": &[]work.EpicRow{}, "epic.show": &work.EpicView{}}[tc.id]
				if into != nil {
					if err := app.Decode(res.Data, into); err != nil {
						t.Errorf("%v\n%s", err, res.Data)
					}
				}
			}
			var want any
			if tc.data != "" {
				if err := json.Unmarshal([]byte(tc.data), &want); err != nil {
					t.Fatal(err)
				}
				if !holds(want, data) {
					t.Errorf("data %s", res.Data)
				}
			}
		})
	}
}

// The golden file is the output of the Swift epic.scope on the same project.
func TestEpicScopeAsTheApp(t *testing.T) {
	r := newPlanRig(t, nil, nil, work.Signals{}, "scope_project.json")
	raw, err := os.ReadFile("testdata/scope_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden []struct {
		Args    json.RawMessage `json:"args"`
		Summary string          `json:"summary"`
		Data    any             `json:"data"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	for _, g := range golden {
		res, data := r.call("epic.scope", string(g.Args))
		if res.Summary != g.Summary || !reflect.DeepEqual(data, g.Data) {
			t.Errorf("%s: %q %s", g.Args, res.Summary, res.Data)
		}
	}
}

func TestRelations(t *testing.T) {
	const count = 25
	key := func(n int) string { return fmt.Sprintf("FAKE-%d", n) }
	keys := []string{}
	for n := 1; n <= count; n++ {
		keys = append(keys, key(n))
	}
	project := func(changed time.Time) source.TrackerRead {
		ref := sessionbook.ProjectRef{Account: vendorbook.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}
		read := source.TrackerRead{Summary: source.Project{Ref: ref, Identifier: "FAKE"}, FetchedAt: time.Now(),
			StatusOptions: []source.StatusOption{{ID: "todo", Group: "unstarted"}, {ID: "done", Group: "completed"}}}
		for n := 1; n <= count+1; n++ {
			i := source.Item{ID: key(n), Key: key(n), StatusOptionID: "todo", UpdatedAt: changed}
			if n > count {
				i.StatusOptionID = "done"
			}
			read.Items = append(read.Items, i)
		}
		return read
	}
	progress := func(r *planRig, loaded, failed int) {
		r.t.Helper()
		if l, total, f := r.rel.Progress(keys); l != loaded || total != count || f != failed {
			r.t.Errorf("progress %d of %d, %d failed; want %d and %d", l, total, f, loaded, failed)
		}
	}
	asked := func(r *planRig, user, low int) {
		r.t.Helper()
		if u, l := r.tracker.asked("user"), r.tracker.asked("low"); u != user || l != low {
			r.t.Errorf("%d user and %d low reads; want %d and %d", u, l, user, low)
		}
	}
	load := func(r *planRig, k ...string) {
		r.t.Helper()
		if err := r.rel.Load(r.t.Context(), k); err != nil {
			r.t.Fatal(err)
		}
	}
	// run starts Run and waits until it has no more work.
	run := func(r *planRig) {
		ctx, cancel := context.WithCancel(r.t.Context())
		done := make(chan error, 1)
		go func() { done <- r.rel.Run(ctx) }()
		r.t.Cleanup(func() { cancel(); <-done })
		synctest.Wait()
	}
	for _, tc := range []struct {
		name string
		home bool
		do   func(r *planRig)
	}{
		{"load reads 20 and Run reads the rest", true, func(r *planRig) {
			load(r, keys...)
			progress(r, 20, 0)
			asked(r, 20, 0)
			run(r)
			progress(r, count, 0)
			asked(r, 20, 5)
			if list, ok := r.rel.Of("fake-2"); !ok || len(list) != 1 || list[0].Item.Key != "FAKE-1" {
				r.t.Errorf("of FAKE-2: %v %v", list, ok)
			}
		}},
		{"a slow tracker ends the wait", true, func(r *planRig) {
			r.tracker.delay = 30 * time.Second
			start := time.Now()
			load(r, keys[:3]...)
			if waited := time.Since(start); waited != 20*time.Second {
				r.t.Errorf("waited %v", waited)
			}
			progress(r, 0, 0)
			time.Sleep(11 * time.Second)
			synctest.Wait()
			progress(r, 3, 0)
		}},
		{"an item that changed is read again", true, func(r *planRig) {
			run(r)
			asked(r, 0, count)
			time.Sleep(time.Minute)
			r.put(project(time.Now()))
			synctest.Wait()
			asked(r, 0, 2*count)
			progress(r, count, 0)
		}},
		{"an old record counts as loaded while it is read again", true, func(r *planRig) {
			load(r, keys[:2]...)
			time.Sleep(25 * time.Hour)
			progress(r, 2, 0)
			load(r, keys[:2]...)
			asked(r, 2, 0)
			progress(r, 2, 0)
			run(r)
			asked(r, 2, count)
		}},
		{"a failed read", true, func(r *planRig) {
			r.tracker.fail[key(2)] = true
			load(r, keys[:3]...)
			progress(r, 2, 1)
			run(r)
			asked(r, 3, count-3) // Run does not try the failed key again at once
			r.tracker.fail[key(2)] = false
			load(r, key(2))
			progress(r, count, 0)
		}},
		{"forget", true, func(r *planRig) {
			load(r, keys[:3]...)
			r.rel.Forget("fake-1", key(2))
			progress(r, 1, 0)
			r.rel = work.NewRelations(r.board, r.db)
			progress(r, 1, 0)
			load(r, keys[:3]...)
			asked(r, 5, 0)
		}},
		{"a restart gives the relations of the last read", true, func(r *planRig) {
			load(r, keys[:3]...)
			r.tracker.by[key(2)] = []string{key(3)}
			r.rel.Forget(key(2))
			load(r, key(2))
			r.rel = work.NewRelations(r.board, r.db)
			progress(r, 3, 0)
			if list, ok := r.rel.Of("fake-2"); !ok || len(list) != 1 || list[0].Item.Key != "FAKE-3" {
				r.t.Errorf("of FAKE-2: %v %v", list, ok)
			}
		}},
		{"a daemon that is not home reads none", false, func(r *planRig) {
			run(r)
			asked(r, 0, 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newPlanRig(t, nil, func() bool { return tc.home }, work.Signals{})
				r.put(project(time.Now()))
				for n := 2; n <= count; n++ {
					r.tracker.by[key(n)] = []string{key(n - 1)}
				}
				tc.do(r)
			})
		})
	}
}

// listTracker also lists the relations of a project with one call, as the built-in tracker does.
type listTracker struct{ *relTracker }

func (t listTracker) ProjectRelations(_ context.Context, p vendorbook.ProjectRef) (map[string][]source.ItemRelation, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[string][]source.ItemRelation{}
	for key, by := range t.by {
		out[key] = nil
		for _, k := range by {
			out[key] = append(out[key], source.ItemRelation{Kind: source.RelBlockedBy, Item: sessionbook.ItemRef{Project: p, ID: k, Key: k}})
		}
	}
	return out, nil
}

func TestListedRelationsAfterARestart(t *testing.T) {
	r := newPlanRig(t, nil, nil, work.Signals{})
	r.board = work.NewBoard(work.Options{Docs: r.docs, Vendors: vendors{listTracker{r.tracker}}, Settings: r.settings, Machine: device})
	r.rel = work.NewRelations(r.board, r.db)
	ref := sessionbook.ProjectRef{Account: vendorbook.AccountID{Provider: "fake-tracker", ID: "fake"}, ID: "p1", Key: "FAKE"}
	at := time.Now()
	// read puts a new read of the project, lists its relations and restarts. want has the key that blocks each item.
	// "" is no relation, and "gone" is no record.
	read := func(by map[string][]string, want map[string]string) {
		t.Helper()
		at = at.Add(time.Minute)
		p := source.TrackerRead{Summary: source.Project{Ref: ref, Identifier: "FAKE"}, FetchedAt: at}
		for k := range by {
			p.Items = append(p.Items, source.Item{ID: k, Key: k})
		}
		r.tracker.by = by
		r.put(p)
		r.board.Changed()
		if err := r.rel.Load(t.Context(), slices.Collect(maps.Keys(by))); err != nil {
			t.Fatal(err)
		}
		r.rel = work.NewRelations(r.board, r.db)
		for key, blocker := range want {
			list, loaded := r.rel.Of(key)
			got := "gone"
			if loaded {
				got = ""
				for _, rel := range list {
					got += rel.Item.Key
				}
			}
			if got != blocker {
				t.Errorf("of %s: %q, want %q", key, got, blocker)
			}
		}
	}
	read(map[string][]string{"FAKE-1": nil, "FAKE-2": {"FAKE-1"}, "FAKE-3": nil},
		map[string]string{"FAKE-1": "", "FAKE-2": "FAKE-1", "FAKE-3": ""})
	read(map[string][]string{"FAKE-2": {"FAKE-3"}, "FAKE-3": nil},
		map[string]string{"FAKE-1": "gone", "FAKE-2": "FAKE-3", "FAKE-3": ""})
}
