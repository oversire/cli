package review_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
)

// member serves h as the member machine of the group.
func member(t *testing.T, machine string, h http.Handler) fleet.GroupMember {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(port)
	return fleet.GroupMember{Machine: machine, Host: s.Listener.Addr().String(), Port: n}
}

// daemonMember serves the reviews of a second engine on mini, to the daemon of mbp. Its group has the key APP-2.
func daemonMember(t *testing.T) (*review.Engine, fleet.GroupMember) {
	t.Helper()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	w.Commit(filepath.Join(w.Group("app-2", "app"), "app"), "Work on the member", map[string]string{"m.go": "package lib\n"})
	r := review.NewRig(t, w.Root)
	r.Self = "mini"
	e := r.Restart(w.Root)
	mux := http.NewServeMux()
	for _, r := range server.NewReviewRoutes(e, server.ReviewDeps{Machines: myMachines(t, "mini")}).Routes() {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{DeviceID: "d-mbp", Kind: string(fleet.DeviceDaemon), Machine: "mbp"})))
		})
	}
	return e, member(t, "mini", mux)
}

// writeBook runs the actions of the tracker writes and keeps them as "<action> <key> <status or body>".
type writeBook struct {
	mu  sync.Mutex
	got []string
}

func (b *writeBook) Run(_ context.Context, id string, c app.Call) (app.Answer, error) {
	var in struct{ Key, Status, Body string }
	if err := json.Unmarshal(c.Args, &in); err != nil {
		return app.Answer{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.got = append(b.got, id+" "+in.Key+" "+in.Status+in.Body)
	return app.Answer{}, nil
}

func TestOtherMachines(t *testing.T) {
	t.Parallel()
	_, r, _ := review.CodeRig(t)
	mini, miniMember := daemonMember(t)
	// An old member has no route for a new path, and refuses a field that it does not know.
	old := member(t, "old", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			http.NotFound(w, req)
			return
		}
		server.WriteError(w, http.StatusBadRequest, `The body is not valid JSON: json: unknown field "x"`)
	}))
	closed := httptest.NewServer(nil)
	top := fleet.GroupMember{Machine: "top", Host: closed.Listener.Addr().String()}
	closed.Close()

	acts := &writeBook{}
	_, tailnet := serveDeps(t, r.Engine, server.ReviewDeps{Machines: myMachines(t, "mbp", miniMember, old, top), Acts: acts})
	paired := []string{"Authorization", "Bearer good"}

	code, body := send(t, "GET", tailnet+"/v1/reviews?all=1&kind=code", "", paired...)
	page := decodeAs[review.ReviewsPage](t, body)
	var rows []string
	for _, s := range page.Reviews {
		rows = append(rows, s.Key+" "+s.Machine)
	}
	slices.Sort(rows)
	machines := []review.ReviewMachine{{Machine: "mbp"}, {Machine: "mini"}, {Machine: "old", Error: "Update oversire on old."}, {Machine: "top", Error: "top does not answer."}}
	if code != 200 || !slices.Equal(rows, []string{"APP-1 mbp", "APP-2 mini"}) || !reflect.DeepEqual(page.Machines, machines) {
		t.Fatal(code, body)
	}

	draft := `{"anchor":{"repo":"app","path":"m.go","line":1},"text":"Name it."}`
	for _, c := range []struct {
		name, method, path, body string
		header                   []string
		code                     int
		want                     string
	}{
		{"detail", "GET", "/v1/reviews/app-2?machine=mini", "", paired, 200, `"machine":"mini"`},
		{"diff", "GET", "/v1/reviews/APP-2/diff?repo=app&path=m.go&machine=mini", "", paired, 200, `"path":"m.go"`},
		{"this machine", "GET", "/v1/reviews/APP-1?machine=mbp", "", paired, 200, `"machine":"mbp"`},
		{"comment", "POST", "/v1/reviews/APP-2/comments?machine=mini", draft, paired, 201, `"text":"Name it."`},
		{"agent write", "POST", "/v1/reviews/APP-2/comments?machine=mini", draft, append([]string{app.AgentHeader, "claude s1"}, paired...), 403, "cannot write on another machine"},
		{"agent submit", "POST", "/v1/reviews/APP-2/submit?machine=mini", `{"verdict":"approve","postToTracker":false}`, append([]string{app.AgentHeader, "claude s1"}, paired...), 403, "cannot write"},
		{"daemon write", "POST", "/v1/reviews/APP-2/comments?machine=mini", draft, []string{"Authorization", "Bearer peer"}, 403, "Only an app or the home"},
		{"unknown machine", "GET", "/v1/reviews/APP-2?machine=nas", "", paired, 404, "No machine nas in the group."},
		{"old member, new route", "GET", "/v1/reviews/APP-2/links?machine=old", "", paired, 409, "Update oversire on old."},
		{"old member, new field", "PUT", "/v1/reviews/APP-2/viewed?machine=old", `{"repo":"app","path":"m.go","viewed":true}`, paired, 409, "Update oversire on old."},
		{"submit", "POST", "/v1/reviews/APP-2/submit?machine=mini", `{"verdict":"approve","postToTracker":true,"writeTracker":true}`, paired, 200, `"verdict":"approve"`},
		{"merge", "POST", "/v1/reviews/APP-2/merge?machine=mini", `{"removeGroup":false,"setDone":true}`, paired, 200, `"merged":true`},
	} {
		if code, body := send(t, c.method, tailnet+c.path, c.body, c.header...); code != c.code || !strings.Contains(body, c.want) {
			t.Fatal(c.name, code, body)
		}
	}
	d, err := mini.Get(context.Background(), "APP-2", review.ReviewCode, review.Fold{})
	if err != nil || d.Summary.State != review.ReviewMerged || len(d.Comments) != 1 || len(d.Rounds) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	// The home writes to the tracker, after the member gives its result.
	if len(acts.got) != 3 || !strings.HasPrefix(acts.got[0], "item.comment APP-2 **Code review round 1 · Approve**") ||
		!strings.Contains(acts.got[0], "- `app/m.go:1`: Name it.") || !strings.Contains(acts.got[0], "sent by the daemon on mini.") ||
		!strings.HasPrefix(acts.got[1], "item.comment APP-2 **Merged locally** on mini. Not pushed.\n- `app` into `main` at `") || acts.got[2] != "item.setStatus APP-2 done" {
		t.Fatalf("%q", acts.got)
	}
	// The frames of the member do not reach the clients of the home, so the home sends them.
	var frames []string
	for _, ev := range r.Frames() {
		if ev.Machine == "mini" {
			frames = append(frames, ev.Event+" "+ev.Key)
		}
	}
	if !slices.Equal(frames, []string{"review.changed APP-2", "review.changed APP-2", "review.merged APP-2"}) {
		t.Fatal(frames)
	}
}

func TestListAllAsksWithFold(t *testing.T) {
	t.Parallel()
	var query string
	mini := member(t, "mini", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		query = req.URL.RawQuery
		// An old member ignores keys, so it gives each row.
		server.WriteJSON(w, http.StatusOK, review.ReviewsPage{Reviews: []review.ReviewSummary{{Key: "APP-1"}, {Key: "APP-2"}},
			NotPushed: []work.NotPushed{{Root: "/r", Repo: "app", Base: "main", Ahead: 1}}})
	}))
	off := false
	set := settings.Settings{}
	set.Projects.Settings = map[string]settings.ProjectSettings{"SLING": {FoldSubitems: &off}, "OS": {}}
	loop, _ := serveDeps(t, review.NewRig(t).Engine, server.ReviewDeps{Machines: myMachines(t, "mbp", mini), Settings: func() settings.Settings { return set }})
	code, body := send(t, "GET", loop+"/v1/reviews?all=1&merged=1", "")
	if page := decodeAs[review.ReviewsPage](t, body); code != 200 || len(page.NotPushed) != 1 || page.NotPushed[0].Machine != "mini" || query != "fold=1&merged=1&nofold=SLING" {
		t.Fatal(code, query, body)
	}
	code, body = send(t, "GET", loop+"/v1/reviews?all=1&merged=1&keys=app-2", "")
	if page := decodeAs[review.ReviewsPage](t, body); code != 200 || len(page.Reviews) != 1 || page.Reviews[0].Key != "APP-2" || query != "fold=1&keys=app-2&merged=1&nofold=SLING" {
		t.Fatal(code, query, body)
	}
}
