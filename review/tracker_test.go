package review_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	codereview "github.com/oversire/cli/internal/code/review"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/review"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// writesRig is the home with the groups of FAKE-2 and of its sub-item FAKE-3, which is in progress.
type writesRig struct {
	*pulls
	e    *codereview.Engine
	base string
}

func newWritesRig(t *testing.T) *writesRig {
	t.Helper()
	p := newPulls(t, setup{})
	projects, err := p.tracker.Projects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	items, _ := p.tracker.Items(t.Context(), projects[0].Ref, time.Time{}, 100)
	parent := ""
	for _, i := range items {
		if i.Key == "FAKE-2" {
			parent = i.ID
		}
	}
	if _, err := p.tracker.Create(t.Context(), projects[0].Ref, provider.ItemDraft{Title: "Part", Parent: parent, Status: "doing"}); err != nil {
		t.Fatal(err)
	}
	p.loadItems()
	e := review.NewFoldRig(t, "FAKE-2", "FAKE-3")
	host := serveReviews(t, e, webserver.ReviewDeps{Acts: p.book}, server.Caller{Loopback: true}, nil)
	return &writesRig{pulls: p, e: e, base: "http://" + host}
}

func (r *writesRig) post(path, body string, out any) {
	r.t.Helper()
	res, err := http.Post(r.base+path, "application/json", strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode/100 != 2 || json.Unmarshal(b, out) != nil {
		r.t.Fatal(path, res.StatusCode, string(b))
	}
}

// state gives "<status> <count of comments>" of FAKE-2 and FAKE-3, and the comments.
func (r *writesRig) state() (map[string]string, []string) {
	r.t.Helper()
	projects, _ := r.tracker.Projects(r.t.Context())
	items, _ := r.tracker.Items(r.t.Context(), projects[0].Ref, time.Time{}, 100)
	got, bodies := map[string]string{}, []string{}
	for _, i := range items {
		if i.Key == "FAKE-1" {
			continue
		}
		comments, err := r.tracker.Comments(r.t.Context(), i.Ref(projects[0].Ref))
		if err != nil {
			r.t.Fatal(err)
		}
		got[i.Key] = fmt.Sprintf("%s %d", i.StatusOptionID, len(comments))
		for _, c := range comments {
			bodies = append(bodies, c.Body)
		}
	}
	return got, bodies
}

func TestSubmitWritesTracker(t *testing.T) {
	t.Parallel()
	r := newWritesRig(t)
	var round wire.ReviewRound
	r.post("/v1/reviews/FAKE-3/submit", `{"verdict":"approve","postToTracker":true}`, &round)
	if got, _ := r.state(); !maps.Equal(got, map[string]string{"FAKE-2": "todo 0", "FAKE-3": "doing 0"}) {
		t.Fatal("a submit with no writeTracker writes", got)
	}

	var comment wire.ReviewComment
	r.post("/v1/reviews/FAKE-2/comments", `{"anchor":{"repo":"app","path":"fake-2.go","line":1},"text":"Name\nit."}`, &comment)
	r.post("/v1/reviews/FAKE-2/submit", `{"verdict":"requestChanges","summary":"Not yet.","postToTracker":true,"writeTracker":true}`, &round)
	got, bodies := r.state()
	want := "**Code review round 1 · Request changes**\n\nNot yet.\n\n- `app/fake-2.go:1`: Name it.\n\n_OverSire review, sent by the daemon on mbp._"
	if round.TrackerError != "" || !maps.Equal(got, map[string]string{"FAKE-2": "todo 1", "FAKE-3": "doing 0"}) || bodies[0] != want {
		t.Fatal(round.TrackerError, got, bodies)
	}

	// An approved plan sets the item and its sub-items to Todo.
	if _, err := r.e.PutPlan("FAKE-2", wire.PlanDoc{Key: "FAKE-2", Version: 1, Root: t.TempDir(), Blocks: []wire.PlanBlock{{ID: "goal", Heading: "Goal", Markdown: "Do it."}}}); err != nil {
		t.Fatal(err)
	}
	r.post("/v1/reviews/FAKE-2/comments", `{"kind":"plan","anchor":{"block":"goal"},"text":"Good."}`, &comment)
	r.post("/v1/reviews/FAKE-2/submit", `{"kind":"plan","verdict":"approve","postToTracker":false,"writeTracker":true}`, &round)
	if got, _ := r.state(); round.TrackerError != "" || !maps.Equal(got, map[string]string{"FAKE-2": "todo 1", "FAKE-3": "todo 0"}) {
		t.Fatal(round.TrackerError, got)
	}
}

func TestMergeSetsDone(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, key, body string
		fail            bool
		want            map[string]string
		trackerError    string
	}{
		{"no setDone", "FAKE-2", `{"removeGroup":false,"items":["FAKE-3","FAKE-2"]}`, false, map[string]string{"FAKE-2": "todo 0", "FAKE-3": "doing 0"}, ""},
		{"one item", "FAKE-3", `{"removeGroup":false,"setDone":true}`, false, map[string]string{"FAKE-2": "todo 0", "FAKE-3": "done 1"}, ""},
		{"parent with an open part", "FAKE-2", `{"removeGroup":false,"setDone":true}`, false, map[string]string{"FAKE-2": "todo 1", "FAKE-3": "doing 0"}, ""},
		{"parent and part", "FAKE-2", `{"removeGroup":true,"items":["FAKE-3","FAKE-2"],"setDone":true}`, false, map[string]string{"FAKE-2": "done 1", "FAKE-3": "done 1"}, ""},
		{"the tracker fails", "FAKE-3", `{"removeGroup":false,"setDone":true}`, true, map[string]string{"FAKE-2": "todo 0", "FAKE-3": "doing 1"}, "FAKE-3: Could not set 1 of 1 items to Done"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newWritesRig(t)
			r.flaky.fail.Store(c.fail)
			var res wire.MergeResult
			r.post("/v1/reviews/"+c.key+"/merge", c.body, &res)
			got, bodies := r.state()
			if !res.Merged || res.TrackerError != c.trackerError || !maps.Equal(got, c.want) {
				t.Fatal(res, got)
			}
			for _, b := range bodies {
				if !strings.HasPrefix(b, "**Merged locally** on mbp. Not pushed.\n- `app` into `main` at `") {
					t.Fatal(b)
				}
			}
		})
	}
}
