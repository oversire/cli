package review_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/code/review/reviewtest"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
)

// mergedRig is a rig after the merge of the review APP-1, with the removal of its group.
func mergedRig(t *testing.T) (*reviewtest.WS, *review.Rig) {
	t.Helper()
	w, _, _, _, _ := reviewtest.TwoCommitWS(t, false)
	r := review.NewRig(t, w.Root)
	if res, err := r.Merge(context.Background(), "APP-1", review.MergeRequest{RemoveGroup: true}); err != nil || !res.Merged || res.Error != "" {
		t.Fatalf("%v %+v", err, res)
	}
	return w, r
}

// myMachines is "My machines" as the machine self sees it, with mbp as the home.
func myMachines(t *testing.T, self string, others ...fleet.GroupMember) *fleet.Roster {
	t.Helper()
	s := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), memSecrets{}, peer.New(http.DefaultClient), time.Now)
	s.Log = slog.New(slog.DiscardHandler)
	me := fleet.GroupMember{Machine: self}
	if err := s.EnsureCreated(me); err != nil {
		t.Fatal(err)
	}
	if self != "mbp" {
		others = append(others, fleet.GroupMember{Machine: "mbp"})
	}
	if len(others) == 0 {
		return s
	}
	if err := s.Adopt(fleet.JoinResult{Secret: base64.StdEncoding.EncodeToString(make([]byte, 32)), Group: fleet.Group{ID: "g1", Home: "mbp",
		Members: append([]fleet.GroupMember{me}, others...),
		Devices: []fleet.GroupDevice{{DeviceID: "d-" + self, Name: "oversire on " + self, Kind: fleet.DeviceDaemon, Machine: self}}}}); err != nil {
		t.Fatal(err)
	}
	return s
}

type memSecrets map[string]string

func (s memSecrets) Set(_ context.Context, a, v string) error { s[a] = v; return nil }
func (s memSecrets) Get(_ context.Context, a string) (string, error) {
	return s[a], nil
}
func (s memSecrets) Delete(_ context.Context, a string) { delete(s, a) }

// serve puts the routes on a loopback mux and on a Tailscale mux, as the server does: a LoopbackOnly route
// is not on the Tailscale mux. On Tailscale, "Bearer good" is an app and "Bearer peer" is a daemon of the group. "Bearer home" is
// the daemon of home.
func serve(t *testing.T, e *review.Engine) (loop, tailnet string) {
	t.Helper()
	return serveDeps(t, e, server.ReviewDeps{})
}

// serveDeps is serve with the route parts of d. With no d.Machines, mbp is the home of a group of one.
func serveDeps(t *testing.T, e *review.Engine, d server.ReviewDeps) (loop, tailnet string) {
	t.Helper()
	if d.Machines == nil {
		d.Machines = myMachines(t, "mbp")
	}
	if d.Settings == nil {
		d.Settings = func() settings.Settings { return settings.Settings{} }
	}
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	callers := map[string]server.Caller{
		"Bearer good": {DeviceID: "D1", Name: "mba app", Kind: string(fleet.DeviceApp)},
		"Bearer peer": {DeviceID: "D2", Name: "mini", Kind: string(fleet.DeviceDaemon), Machine: "mini"},
		"Bearer home": {DeviceID: "D3", Name: "mbp", Kind: string(fleet.DeviceDaemon), Machine: "mbp"},
	}
	for _, r := range server.NewReviewRoutes(e, d).Routes() {
		loopMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		})
		if r.Access == server.LoopbackOnly {
			continue
		}
		netMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			c, ok := callers[req.Header.Get("Authorization")]
			if !ok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), c)))
		})
	}
	l, n := httptest.NewServer(loopMux), httptest.NewServer(netMux)
	t.Cleanup(func() { l.Close(); n.Close() })
	return l.URL, n.URL
}

func send(t *testing.T, method, url, body string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func decodeAs[T any](t *testing.T, body string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v
}

func TestRoutes(t *testing.T) {
	t.Parallel()
	w, r, g := review.CodeRig(t)
	loop, tailnet := serve(t, r.Engine)
	app := []string{"Authorization", "Bearer good"}
	peer := []string{"Authorization", "Bearer peer"}

	code, body := send(t, "GET", tailnet+"/v1/reviews?kind=code", "", app...)
	page := decodeAs[review.ReviewsPage](t, body)
	if code != 200 || len(page.Reviews) != 1 || page.Reviews[0].Key != "APP-1" || page.NotPushed == nil {
		t.Fatal(code, body)
	}
	if code, body = send(t, "GET", loop+"/v1/reviews?kind=other", ""); code != 400 || !strings.HasPrefix(body, `{"error":`) {
		t.Fatal(code, body)
	}
	// The key in the path can be in lower case.
	code, body = send(t, "GET", tailnet+"/v1/reviews/app-1", "", app...)
	if d := decodeAs[review.ReviewDetail](t, body); code != 200 || len(d.Files) != 2 {
		t.Fatal(code, body)
	}
	if code, _ = send(t, "GET", tailnet+"/v1/reviews/APP-1/diff?repo=app&path=n.go", "", peer...); code != 200 {
		t.Fatal("a peer daemon reads", code)
	}
	code, body = send(t, "GET", loop+"/v1/reviews/APP-1/diff?repo=app&path=n.go&context=full", "")
	if d := decodeAs[review.FileDiff](t, body); code != 200 || !d.Full || !strings.Contains(body, `"full":true`) {
		t.Fatal(code, body)
	}
	if code, body = send(t, "GET", loop+"/v1/reviews/APP-1/diff?repo=app&path=n.go&context=x", ""); code != 400 || !strings.Contains(body, "only be full") {
		t.Fatal(code, body)
	}
	if code, body = send(t, "GET", loop+"/v1/reviews/APP-1/diff?repo=app", ""); code != 400 {
		t.Fatal(code, body)
	}
	if code, _ = send(t, "GET", loop+"/v1/reviews/APP-9", ""); code != 404 {
		t.Fatal(code)
	}

	draft := `{"anchor":{"repo":"app","path":"n.go","line":3},"text":"Rename."}`
	if code, body = send(t, "POST", tailnet+"/v1/reviews/APP-1/comments", draft, peer...); code != 403 {
		t.Fatal("a peer daemon writes", code, body)
	}
	if code, body = send(t, "POST", tailnet+"/v1/reviews/APP-1/comments", `{"text":"x","extra":1}`, app...); code != 400 {
		t.Fatal(code, body)
	}
	code, body = send(t, "POST", tailnet+"/v1/reviews/APP-1/comments", draft, app...)
	c := decodeAs[review.ReviewComment](t, body)
	if code != 201 || c.Excerpt != "func N() {}" {
		t.Fatal(code, body)
	}
	cpath := "/v1/reviews/APP-1/comments/" + c.ID
	if code, body = send(t, "PATCH", tailnet+cpath, `{"text":"Rename N."}`, app...); code != 200 || decodeAs[review.ReviewComment](t, body).Text != "Rename N." {
		t.Fatal(code, body)
	}
	if code, _ = send(t, "PUT", tailnet+"/v1/reviews/APP-1/viewed", `{"repo":"app","path":"n.go","viewed":true}`, app...); code != 204 {
		t.Fatal(code)
	}
	other := decodeAs[review.ReviewComment](t, func() string {
		_, b := send(t, "POST", loop+"/v1/reviews/APP-1/comments", `{"anchor":{"repo":"app","path":"n.go","line":5},"text":"Drop."}`)
		return b
	}())
	if code, _ = send(t, "DELETE", tailnet+"/v1/reviews/APP-1/comments/"+other.ID+"?kind=code", "", app...); code != 204 {
		t.Fatal(code)
	}

	// The agent calls are not on Tailscale.
	for _, x := range []struct{ method, path, body string }{
		{"POST", cpath + "/reply", `{"text":"Done."}`},
		{"POST", "/v1/reviews/APP-1/ready", `{}`},
		{"PUT", "/v1/reviews/APP-1/plan", `{"key":"APP-1","version":1,"blocks":[{"id":"a","heading":"A","markdown":""}]}`},
	} {
		if code, _ = send(t, x.method, tailnet+x.path, x.body, app...); code != 404 && code != 405 {
			t.Fatalf("%s %s on Tailscale: %d", x.method, x.path, code)
		}
	}

	r.Book.Put(reviewtest.Session("s1", session.PhaseWaiting, r.Clock.Now(), filepath.Join(g, "app")))
	code, body = send(t, "POST", tailnet+"/v1/reviews/APP-1/submit", `{"verdict":"requestChanges","summary":"One thing."}`, app...)
	if round := decodeAs[review.ReviewRound](t, body); code != 200 || round.Delivery != review.DeliverySent || round.Count != 1 {
		t.Fatal(code, body)
	}
	if code, body = send(t, "PATCH", tailnet+cpath, `{"text":"Later."}`, app...); code != 409 {
		t.Fatal(code, body)
	}
	if code, body = send(t, "POST", loop+cpath+"/reply", `{"text":"Renamed."}`); code != 200 || decodeAs[review.ReviewComment](t, body).State != review.CommentAnswered {
		t.Fatal(code, body)
	}
	if code, body = send(t, "POST", loop+"/v1/reviews/APP-1/ready", `{"note":"Renamed."}`); code != 200 || decodeAs[review.ReviewSummary](t, body).Note != "Renamed." {
		t.Fatal(code, body)
	}
	if code, body = send(t, "POST", tailnet+"/v1/reviews/APP-1/fix?kind=plan", "", app...); code != 400 {
		t.Fatal(code, body)
	}

	// A change in the primary checkout in a file of the branch fails the check: 409.
	w.Write(filepath.Join(w.Root, "app", "lib.go"), "changed\n")
	if code, body = send(t, "POST", tailnet+"/v1/reviews/APP-1/merge", `{"removeGroup":false}`, app...); code != 409 {
		t.Fatal(code, body)
	}
	w.Git(filepath.Join(w.Root, "app"), "checkout", "-q", "lib.go")
	r.Clock.Add(review.SendWait)
	code, body = send(t, "POST", tailnet+"/v1/reviews/APP-1/merge", `{"removeGroup":true}`, app...)
	if res := decodeAs[review.MergeResult](t, body); code != 200 || !res.Merged || !res.Removed {
		t.Fatal(code, body)
	}

	// A plan from loopback.
	root := t.TempDir()
	plan := `{"key":"APP-2","version":1,"root":` + strconv.Quote(root) + `,"blocks":[{"id":"goal","heading":"Goal","markdown":"x"}]}`
	if code, body = send(t, "PUT", loop+"/v1/reviews/app-2/plan", plan); code != 200 || decodeAs[review.PlanDoc](t, body).Version != 1 {
		t.Fatal(code, body)
	}
	if code, body = send(t, "POST", loop+"/v1/reviews/APP-2/ready", `{"kind":"plan"}`); code != 200 || decodeAs[review.ReviewSummary](t, body).Kind != review.ReviewPlan {
		t.Fatal(code, body)
	}
}

func TestUnapproveRoute(t *testing.T) {
	t.Parallel()
	_, r, _ := review.CodeRig(t)
	_, tailnet := serve(t, r.Engine)
	app := []string{"Authorization", "Bearer good"}
	peer := []string{"Authorization", "Bearer peer"}
	url := tailnet + "/v1/reviews/APP-1/approval"
	if code, body := send(t, "POST", tailnet+"/v1/reviews/APP-1/submit", `{"verdict":"approve"}`, app...); code != 200 {
		t.Fatal(code, body)
	}
	if code, body := send(t, "DELETE", url, "", peer...); code != 403 {
		t.Fatal("a peer daemon withdraws", code, body)
	}
	if code, body := send(t, "DELETE", url, "", app...); code != 204 {
		t.Fatal(code, body)
	}
	if code, body := send(t, "DELETE", url, "", app...); code != 404 || !strings.Contains(body, "APP-1 has no approval.") {
		t.Fatal(code, body)
	}
}

func TestMergeCallerOnlyOnLoopback(t *testing.T) {
	t.Parallel()
	_, r, _ := review.CodeRig(t)
	loop, tailnet := serve(t, r.Engine)
	body := `{"removeGroup":false,"caller":{"harnessSession":"h1"}}`
	code, text := send(t, "POST", tailnet+"/v1/reviews/APP-1/merge", body, "Authorization", "Bearer good")
	if code != 403 || !strings.Contains(text, "Only an agent on this machine") {
		t.Fatal(code, text)
	}
	if code, text = send(t, "POST", loop+"/v1/reviews/APP-1/merge", `{"removeGroup":false,"caller":{}}`); code != 400 {
		t.Fatal(code, text)
	}
	code, text = send(t, "POST", loop+"/v1/reviews/APP-1/merge", body)
	if res := decodeAs[review.MergeResult](t, text); code != 200 || !res.Merged {
		t.Fatal(code, text)
	}
}

func TestUpdatePRRoute(t *testing.T) {
	t.Parallel()
	w, r, g := review.CodeRig(t)
	wt := filepath.Join(g, "app")
	pr := review.PROf("app", w.Git(wt, "branch", "--show-current"), w.Git(wt, "rev-parse", "HEAD"), 7, review.PROpen)
	if _, err := r.Ready(context.Background(), "APP-1", review.ReviewReady{Mode: review.ReviewModePR, PRs: []review.ReviewPR{pr}}); err != nil {
		t.Fatal(err)
	}
	loop, tailnet := serve(t, r.Engine)
	app := []string{"Authorization", "Bearer good"}
	peer := []string{"Authorization", "Bearer peer"}
	pr.State = review.PRMerged
	data, _ := json.Marshal(review.PRUpdate{PRs: []review.ReviewPR{pr}, Cleanup: true})
	if code, body := send(t, "PUT", tailnet+"/v1/reviews/APP-1/prs", string(data), peer...); code != 403 {
		t.Fatal("a peer daemon writes", code, body)
	}
	if code, body := send(t, "PUT", tailnet+"/v1/reviews/APP-9/prs", string(data), app...); code != 404 {
		t.Fatal(code, body)
	}
	if code, body := send(t, "PUT", tailnet+"/v1/reviews/APP-1/prs", `{"prs":[],"cleanup":true,"extra":1}`, app...); code != 400 {
		t.Fatal(code, body)
	}
	code, body := send(t, "PUT", tailnet+"/v1/reviews/APP-1/prs", string(data), app...)
	if res := decodeAs[review.PRUpdateResult](t, body); code != 200 || res.Key != "APP-1" || !res.Merged || !res.Removed {
		t.Fatal(code, body)
	}
	for _, header := range [][]string{nil, {"Authorization", "Bearer home"}} {
		url := tailnet
		if header == nil {
			url = loop
		}
		if code, body = send(t, "PUT", url+"/v1/reviews/APP-1/prs", string(data), header...); code != 200 {
			t.Fatal(code, body)
		}
	}
}

// Autopilot of the home approves a plan and merges on the machine of the review. Another daemon does not.
func TestHomeSubmitsAndMerges(t *testing.T) {
	t.Parallel()
	_, r, _ := review.CodeRig(t)
	_, tailnet := serve(t, r.Engine)
	for _, c := range []struct{ path, body string }{
		{"/v1/reviews/APP-1/submit", `{"verdict":"approve"}`},
		{"/v1/reviews/APP-1/merge", `{"removeGroup":false}`},
	} {
		if code, body := send(t, "POST", tailnet+c.path, c.body, "Authorization", "Bearer peer"); code != 403 {
			t.Errorf("another daemon: %s %d %s", c.path, code, body)
		}
		if code, body := send(t, "POST", tailnet+c.path, c.body, "Authorization", "Bearer home"); code != 200 {
			t.Errorf("home: %s %d %s", c.path, code, body)
		}
	}
}

func TestBackfillRoute(t *testing.T) {
	t.Parallel()
	w, r := mergedRig(t)
	// A record from an older daemon has no landed range.
	docs := r.DB.Docs("code.reviews")
	var old map[string]any
	if found, err := docs.Get(t.Context(), "code-APP-1", &old); err != nil || !found {
		t.Fatal(found, err)
	}
	delete(old, "landed")
	delete(old, "backfilled")
	if err := docs.Put(t.Context(), "code-APP-1", old); err != nil {
		t.Fatal(err)
	}
	loop, tailnet := serve(t, r.Restart(w.Root))
	code, body := send(t, "POST", loop+"/v1/reviews/backfill", `{"dryRun":true}`)
	res := decodeAs[review.BackfillResult](t, body)
	if code != 200 || len(res.Rows) != 1 || res.Checked != 1 {
		t.Fatal(code, body)
	}
	if code, _ := send(t, "POST", tailnet+"/v1/reviews/backfill", `{}`, "Authorization", "Bearer good"); code != 404 && code != 405 {
		t.Fatalf("the route is on the tailnet: %d", code)
	}
}

func TestMergedListNeedsParam(t *testing.T) {
	t.Parallel()
	_, r := mergedRig(t)
	if got, err := r.List(context.Background(), review.ReviewCode, review.Fold{}); err != nil || len(got.Reviews) != 0 {
		t.Fatalf("%v %+v", err, got)
	}
	loop, _ := serve(t, r.Engine)
	code, body := send(t, "GET", loop+"/v1/reviews", "")
	if code != 200 || len(decodeAs[review.ReviewsPage](t, body).Reviews) != 0 {
		t.Fatal(code, body)
	}
	code, body = send(t, "GET", loop+"/v1/reviews?merged=1", "")
	page := decodeAs[review.ReviewsPage](t, body)
	if code != 200 || len(page.Reviews) != 1 || page.Reviews[0].MergedAt == nil || len(page.Reviews[0].Landed) != 1 || page.Reviews[0].State != review.ReviewMerged {
		t.Fatal(code, body)
	}
	for keys, want := range map[string]int{"app-1,APP-9": 1, "APP-9": 0} {
		_, body = send(t, "GET", loop+"/v1/reviews?merged=1&keys="+keys, "")
		if got := decodeAs[review.ReviewsPage](t, body).Reviews; len(got) != want || got == nil {
			t.Errorf("keys=%s: %s", keys, body)
		}
	}
}

func TestRoutesFold(t *testing.T) {
	t.Parallel()
	w := reviewtest.FoldWS(t, "oversire-400", "oversire-401", "oversire-402")
	r := review.BoundRig(t, reviewtest.Family(w.Root), w.Root)
	loop, _ := serve(t, r.Engine)
	code, body := send(t, "GET", loop+"/v1/reviews?kind=code&fold=1", "")
	if page := decodeAs[review.ReviewsPage](t, body); code != 200 || len(page.Reviews) != 1 || len(page.Reviews[0].Parts) != 3 {
		t.Fatal(code, body)
	}
	_, body = send(t, "GET", loop+"/v1/reviews?kind=code", "")
	if page := decodeAs[review.ReviewsPage](t, body); len(page.Reviews) != 3 {
		t.Fatal(body)
	}
	code, body = send(t, "GET", loop+"/v1/reviews/OVERSIRE-400?fold=1", "")
	if d := decodeAs[review.ReviewDetail](t, body); code != 200 || len(d.Files) != 3 {
		t.Fatal(code, body)
	}
}
