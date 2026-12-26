package review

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

	"github.com/oversire/cli/internal/code/review/reviewtest"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// member serves h as the member machine of the group.
func member(t *testing.T, machine string, h http.Handler) wire.GroupMember {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(port)
	return wire.GroupMember{Machine: machine, Host: s.Listener.Addr().String(), Port: n}
}

// daemonMember serves the reviews of a second engine on mini, to the daemon of mbp. Its group has the key APP-2.
func daemonMember(t *testing.T) (*Engine, wire.GroupMember) {
	t.Helper()
	w := reviewtest.NewWS(t)
	w.Repo("app")
	w.Commit(filepath.Join(w.Group("app-2", "app"), "app"), "Work on the member", map[string]string{"m.go": "package lib\n"})
	r := newRig(t, w.Root)
	r.Self = "mini"
	e := r.engine(w.Root)
	mux := http.NewServeMux()
	for _, r := range NewRoutes(e, RouteDeps{Machines: myMachines(t, "mini")}).Routes() {
		mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{DeviceID: "d-mbp", Kind: string(wire.DeviceDaemon), Machine: "mbp"})))
		})
	}
	return e, member(t, "mini", mux)
}

// writeBook is an action book that keeps the tracker writes as "<action> <key> <status or body>".
type writeBook struct {
	*action.Book
	mu  sync.Mutex
	got []string
}

func newWriteBook() *writeBook {
	b := &writeBook{Book: action.NewBook(action.Options{Machine: "mbp"})}
	for _, id := range []string{"item.comment", "item.setStatus"} {
		b.Add(action.Spec{ID: id, Title: id, Help: id, Kind: action.Change, Command: "item",
			Run: func(_ context.Context, c action.Call) (action.Answer, error) {
				var in struct{ Key, Status, Body string }
				if err := json.Unmarshal(c.Args, &in); err != nil {
					return action.Answer{}, err
				}
				b.mu.Lock()
				defer b.mu.Unlock()
				b.got = append(b.got, id+" "+in.Key+" "+in.Status+in.Body)
				return action.Answer{}, nil
			}})
	}
	return b
}

func TestOtherMachines(t *testing.T) {
	t.Parallel()
	_, r, _ := codeRig(t)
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
	top := wire.GroupMember{Machine: "top", Host: closed.Listener.Addr().String()}
	closed.Close()

	acts := newWriteBook()
	_, tailnet := serveDeps(t, r.Engine, RouteDeps{Machines: myMachines(t, "mbp", miniMember, old, top), Acts: acts.Book})
	app := []string{"Authorization", "Bearer good"}

	code, body := send(t, "GET", tailnet+"/v1/reviews?all=1&kind=code", "", app...)
	page := decodeAs[wire.ReviewsPage](t, body)
	var rows []string
	for _, s := range page.Reviews {
		rows = append(rows, s.Key+" "+s.Machine)
	}
	slices.Sort(rows)
	machines := []wire.ReviewMachine{{Machine: "mbp"}, {Machine: "mini"}, {Machine: "old", Error: "Update oversire on old."}, {Machine: "top", Error: "top does not answer."}}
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
		{"detail", "GET", "/v1/reviews/app-2?machine=mini", "", app, 200, `"machine":"mini"`},
		{"diff", "GET", "/v1/reviews/APP-2/diff?repo=app&path=m.go&machine=mini", "", app, 200, `"path":"m.go"`},
		{"this machine", "GET", "/v1/reviews/APP-1?machine=mbp", "", app, 200, `"machine":"mbp"`},
		{"comment", "POST", "/v1/reviews/APP-2/comments?machine=mini", draft, app, 201, `"text":"Name it."`},
		{"agent write", "POST", "/v1/reviews/APP-2/comments?machine=mini", draft, append([]string{server.AgentHeader, "claude s1"}, app...), 403, "cannot write on another machine"},
		{"agent submit", "POST", "/v1/reviews/APP-2/submit?machine=mini", `{"verdict":"approve","postToTracker":false}`, append([]string{server.AgentHeader, "claude s1"}, app...), 403, "cannot write"},
		{"daemon write", "POST", "/v1/reviews/APP-2/comments?machine=mini", draft, []string{"Authorization", "Bearer peer"}, 403, "Only an app or the home"},
		{"unknown machine", "GET", "/v1/reviews/APP-2?machine=nas", "", app, 404, "No machine nas in the group."},
		{"old member, new route", "GET", "/v1/reviews/APP-2/links?machine=old", "", app, 409, "Update oversire on old."},
		{"old member, new field", "PUT", "/v1/reviews/APP-2/viewed?machine=old", `{"repo":"app","path":"m.go","viewed":true}`, app, 409, "Update oversire on old."},
		{"submit", "POST", "/v1/reviews/APP-2/submit?machine=mini", `{"verdict":"approve","postToTracker":true,"writeTracker":true}`, app, 200, `"verdict":"approve"`},
		{"merge", "POST", "/v1/reviews/APP-2/merge?machine=mini", `{"removeGroup":false,"setDone":true}`, app, 200, `"merged":true`},
	} {
		if code, body := send(t, c.method, tailnet+c.path, c.body, c.header...); code != c.code || !strings.Contains(body, c.want) {
			t.Fatal(c.name, code, body)
		}
	}
	d, err := mini.Get(context.Background(), "APP-2", wire.ReviewCode, Fold{})
	if err != nil || d.Summary.State != wire.ReviewMerged || len(d.Comments) != 1 || len(d.Rounds) != 1 {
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
	for _, ev := range r.events {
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
		server.WriteJSON(w, http.StatusOK, wire.ReviewsPage{Reviews: []wire.ReviewSummary{},
			NotPushed: []wire.NotPushed{{Root: "/r", Repo: "app", Base: "main", Ahead: 1}}})
	}))
	off := false
	set := settings.Settings{}
	set.Projects.Settings = map[string]settings.ProjectSettings{"SLING": {FoldSubitems: &off}, "OS": {}}
	loop, _ := serveDeps(t, newRig(t).Engine, RouteDeps{Machines: myMachines(t, "mbp", mini), Settings: func() settings.Settings { return set }})
	code, body := send(t, "GET", loop+"/v1/reviews?all=1&merged=1", "")
	if page := decodeAs[wire.ReviewsPage](t, body); code != 200 || len(page.NotPushed) != 1 || page.NotPushed[0].Machine != "mini" || query != "fold=1&merged=1&nofold=SLING" {
		t.Fatal(code, query, body)
	}
}
