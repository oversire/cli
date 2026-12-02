package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/wire"
)

// prDaemon is a fake daemon for the pull request mode: the app-call relay, the review routes and the CI wait.
type prDaemon struct {
	t       *testing.T
	mu      sync.Mutex
	app     func(wire.AppCall) wire.AppCallResult // nil: no app answers
	details map[string]wire.ReviewDetail
	folded  map[string]wire.ReviewDetail // the answer with fold=1
	ci      func(repo, ref string) wire.CIRollup
	readyAt func(w http.ResponseWriter) bool // answers the ready route itself; true is done
	calls   []wire.AppCall
	events  []string
	ready   []wire.ReviewReady
	updates map[string]wire.PRUpdate
	merges  int
}

func newPRDaemon(t *testing.T, c *cli) *prDaemon {
	t.Helper()
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("OVERSIRE_SESSION", "")
	old := waitFloor
	waitFloor = 5 * time.Millisecond
	t.Cleanup(func() { waitFloor = old })
	prSettle = 0
	d := &prDaemon{t: t, details: map[string]wire.ReviewDetail{}, folded: map[string]wire.ReviewDetail{}, updates: map[string]wire.PRUpdate{}}
	mux := http.NewServeMux()
	fail := func(w http.ResponseWriter, code int, msg string) {
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	mux.HandleFunc("POST /v1/app-calls", func(w http.ResponseWriter, r *http.Request) {
		var call wire.AppCall
		json.NewDecoder(r.Body).Decode(&call)
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.app == nil {
			fail(w, http.StatusServiceUnavailable, "No app.")
			return
		}
		d.calls = append(d.calls, call)
		d.events = append(d.events, call.Action)
		res := d.app(call)
		res.ID = call.ID
		json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("GET /v1/reviews/{key}", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		m := d.details
		if r.URL.Query().Get("fold") == "1" && len(d.folded) > 0 {
			m = d.folded
		}
		det, ok := m[r.PathValue("key")]
		if !ok {
			fail(w, http.StatusNotFound, "No review.")
			return
		}
		json.NewEncoder(w).Encode(det)
	})
	mux.HandleFunc("POST /v1/reviews/{key}/ready", func(w http.ResponseWriter, r *http.Request) {
		var rd wire.ReviewReady
		json.NewDecoder(r.Body).Decode(&rd)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.ready = append(d.ready, rd)
		d.events = append(d.events, "ready")
		if d.readyAt != nil && d.readyAt(w) {
			return
		}
		json.NewEncoder(w).Encode(wire.ReviewSummary{Key: r.PathValue("key"), Kind: wire.ReviewCode})
	})
	mux.HandleFunc("PUT /v1/reviews/{key}/prs", func(w http.ResponseWriter, r *http.Request) {
		var u wire.PRUpdate
		json.NewDecoder(r.Body).Decode(&u)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.updates[r.PathValue("key")] = u
		json.NewEncoder(w).Encode(wire.PRUpdateResult{Key: r.PathValue("key"), Merged: true, Removed: u.Cleanup})
	})
	mux.HandleFunc("POST /v1/reviews/{key}/merge", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.merges++
		json.NewEncoder(w).Encode(wire.MergeResult{Merged: true})
	})
	mux.HandleFunc("GET /v1/ci/wait", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		d.mu.Lock()
		d.events = append(d.events, "ci "+q.Get("repo")+" "+q.Get("ref"))
		f := d.ci
		d.mu.Unlock()
		if f == nil {
			fail(w, http.StatusNotFound, "OverSire does not track "+q.Get("repo")+". Add the repo in Settings › Code hosts.")
			return
		}
		json.NewEncoder(w).Encode(f(q.Get("repo"), q.Get("ref")))
	})
	mux.HandleFunc("POST /v1/ci/watches", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	cfg := config.ServeConfig{Port: srv.Listener.Addr().(*net.TCPAddr).Port}
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg, Review: &config.ReviewConfig{Order: []string{"lib", "app"}}}); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *prDaemon) callsOf(action string) []map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []map[string]any
	for _, c := range d.calls {
		if c.Action == action {
			var m map[string]any
			json.Unmarshal(c.Args, &m)
			out = append(out, m)
		}
	}
	return out
}

func appOK(summary string, data any) wire.AppCallResult {
	b, _ := json.Marshal(data)
	return wire.AppCallResult{Status: wire.AppCallOK, Summary: summary, Data: b}
}

func rollup(repo string, state wire.CIRollupState, done bool) wire.CIRollup {
	return wire.CIRollup{Repo: repo, Ref: "#1", State: state, Done: done, Rev: string(state), Runs: []wire.CIRunView{}, Checks: []wire.CICheck{}}
}

func codeOf(err error) int {
	if err == nil {
		return 0
	}
	if e, ok := errors.AsType[*exitError](err); ok {
		return e.code
	}
	return -1
}

// prSetup makes a group APP-1 with a bare origin that holds main.
func prSetup(t *testing.T) (root, wt, origin string) {
	t.Helper()
	root, wt = gitGroup(t)
	origin = filepath.Join(t.TempDir(), "origin.git")
	gitOut(t, root, "init", "-q", "--bare", origin)
	app := filepath.Join(root, "app")
	gitOut(t, app, "remote", "add", "origin", origin)
	gitOut(t, app, "push", "-q", "origin", "main")
	return root, wt, origin
}

func modeAnswer(effective string) func(wire.AppCall) wire.AppCallResult {
	return func(call wire.AppCall) wire.AppCallResult {
		switch call.Action {
		case "project.review":
			return appOK("line", wire.ProjectReview{Project: "APP", Mode: "auto", Effective: effective, Merge: "squash", LandMerges: true, Cleanup: true,
				Repos: []wire.ProjectReviewRepo{{Folder: "app", Repo: "o/app", Base: "main", GithubDefault: "main"}}, Line: "line"})
		case "item.get":
			return appOK("ok", map[string]string{"title": "Add N"})
		case "review.openPR":
			var a map[string]any
			json.Unmarshal(call.Args, &a)
			return appOK("opened", wire.ReviewPR{Repo: "o/app", Folder: "app", Number: 7, URL: "https://github.com/o/app/pull/7",
				Branch: a["branch"].(string), Base: "main", HeadSHA: a["headSha"].(string), State: wire.PROpen})
		}
		return wire.AppCallResult{Status: wire.AppCallFailed, Summary: "unexpected " + call.Action}
	}
}

func TestReadyLocalUnchanged(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPRDaemon(t, c)
	d.app = modeAnswer("local")
	_, wt, _ := prSetup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--note", "Adds N."}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "Review of APP-1 is ready. The user reviews it in OverSire. Do not merge.\n") {
		t.Fatal(out)
	}
	if len(d.ready) != 1 || d.ready[0].Mode != "" || len(d.ready[0].PRs) != 0 || d.ready[0].Root == "" {
		t.Fatalf("%+v", d.ready)
	}
	if len(d.callsOf("review.openPR")) != 0 {
		t.Fatal("a local review opens a PR")
	}
}

func TestReadyPRPushesAndOpens(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPRDaemon(t, c)
	d.app = modeAnswer("pr")
	_, wt, origin := prSetup(t)
	c.wd = wt
	head := gitOut(t, wt, "rev-parse", "HEAD")
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--note", "Adds N."}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "PR #7 is open: https://github.com/o/app/pull/7. Your team reviews it on GitHub.") || strings.Contains(out.String(), "Do not merge") {
		t.Fatal(out)
	}
	if got := gitOut(t, origin, "rev-parse", "app-1"); got != head {
		t.Fatalf("origin has %s, want %s", got, head)
	}
	if len(d.ready) != 1 || d.ready[0].Mode != wire.ReviewModePR || len(d.ready[0].PRs) != 1 || d.ready[0].PRs[0].Number != 7 {
		t.Fatalf("%+v", d.ready)
	}
	open := d.callsOf("review.openPR")
	if len(open) != 1 {
		t.Fatal(open)
	}
	a := open[0]
	body, _ := a["body"].(string)
	if a["key"] != "APP-1" || a["remote"] != origin || a["folder"] != "app" || a["branch"] != "app-1" || a["base"] != "main" ||
		a["title"] != "Add N" || a["headSha"] != head || !strings.Contains(body, "Adds N.") || !strings.Contains(body, "- Add N") || !strings.HasSuffix(body, "Item: APP-1") {
		t.Fatalf("%v", a)
	}
	mode := d.callsOf("project.review")[0]
	if mode["key"] != "APP-1" || len(mode["dirs"].([]any)) == 0 {
		t.Fatalf("%v", mode)
	}

	// --title and --body-file win.
	bf := filepath.Join(t.TempDir(), "body.md")
	os.WriteFile(bf, []byte("My body\n"), 0o644)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--title", "My title", "--body-file", bf}); err != nil {
		t.Fatal(err)
	}
	a = d.callsOf("review.openPR")[1]
	if a["title"] != "My title" || a["body"] != "My body" {
		t.Fatalf("%v", a)
	}
}

func TestReadyUnknownFallsBackLocal(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPRDaemon(t, c)
	errOut := &bytes.Buffer{}
	c.errOut = errOut
	_, wt, origin := prSetup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Review of APP-1 is ready.") || !strings.Contains(errOut.String(), "OverSire did not answer. This review is local. Nothing is pushed.") {
		t.Fatalf("%s | %s", out, errOut)
	}
	if len(d.ready) != 1 || d.ready[0].Mode != "" {
		t.Fatalf("%+v", d.ready)
	}
	if b, _ := os.ReadDir(filepath.Join(origin, "refs", "heads")); len(b) != 1 {
		t.Fatal("something is pushed")
	}
	// An app that does not know the folder gives the same.
	d.app = modeAnswer("unknown")
	errOut.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil || !strings.Contains(errOut.String(), "Nothing is pushed.") {
		t.Fatal(err, errOut)
	}
}

func TestReadyPushFails(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newPRDaemon(t, c)
	d.app = modeAnswer("pr")
	root, wt, _ := prSetup(t)
	gitOut(t, filepath.Join(root, "app"), "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	c.wd = wt
	err := c.dispatch(context.Background(), []string{"review", "ready"})
	if codeOf(err) != 1 || !strings.Contains(err.Error(), "Cannot push app-1 of app") {
		t.Fatal(err)
	}
	if len(d.callsOf("review.openPR")) != 0 || len(d.ready) != 0 {
		t.Fatal("the hand-off goes on after a failed push")
	}
}

func TestReadyOpenFailsAndOldDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newPRDaemon(t, c)
	base := modeAnswer("pr")
	d.app = func(call wire.AppCall) wire.AppCallResult {
		if call.Action == "review.openPR" {
			return wire.AppCallResult{Status: wire.AppCallNotAllowed, Summary: "Add o/app in Project settings › Links › GitHub."}
		}
		return base(call)
	}
	_, wt, _ := prSetup(t)
	c.wd = wt
	err := c.dispatch(context.Background(), []string{"review", "ready"})
	if codeOf(err) != 1 || !strings.Contains(err.Error(), "Add o/app in Project settings") || len(d.ready) != 0 {
		t.Fatal(err)
	}

	d.app = base
	d.readyAt = func(w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"The body is not valid JSON: json: unknown field \"mode\""}`))
		return true
	}
	err = c.dispatch(context.Background(), []string{"review", "ready"})
	if err == nil || !strings.Contains(err.Error(), "Run oversire update") {
		t.Fatal(err)
	}
}

func prDetail(key string, state wire.PRState, prs ...wire.ReviewPR) wire.ReviewDetail {
	for i := range prs {
		prs[i].State = state
	}
	return wire.ReviewDetail{Summary: wire.ReviewSummary{Key: key, Kind: wire.ReviewCode, Mode: wire.ReviewModePR, PRs: prs}}
}

func pr(repo string, n int) wire.ReviewPR {
	_, name, _ := strings.Cut(repo, "/")
	return wire.ReviewPR{Repo: repo, Folder: name, Number: n, URL: "https://github.com/" + repo + "/pull/" + string(rune('0'+n)), Branch: "app-1", Base: "main", HeadSHA: "abc" + name}
}

func mergeClient(t *testing.T) (*cli, *bytes.Buffer, *prDaemon) {
	c, out, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "h1"
		}
		return ""
	}
	c.wd = t.TempDir()
	d := newPRDaemon(t, c)
	return c, out, d
}

func mergeApp(refuse string) func(wire.AppCall) wire.AppCallResult {
	return func(call wire.AppCall) wire.AppCallResult {
		if call.Action == "review.mergePR" && refuse != "" {
			return wire.AppCallResult{Status: wire.AppCallFailed, Summary: refuse}
		}
		if call.Action == "review.mergePR" {
			return appOK("merged", nil)
		}
		return wire.AppCallResult{Status: wire.AppCallFailed, Summary: "no app data"}
	}
}

func TestMergePRExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prs     []wire.ReviewPR
		state   wire.PRState
		ci      wire.CIRollup
		app     func(wire.AppCall) wire.AppCallResult
		args    []string
		code    int
		want    string
		merges  int
		skipCI  bool
		noApp   bool
		noRepos bool
	}{
		{name: "merged", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", wire.CISuccess, true), app: mergeApp(""), want: "APP-1 is merged on GitHub.", merges: 1},
		{name: "no CI run", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", wire.CINone, true), app: mergeApp(""), want: "counts as passed", merges: 1},
		{name: "no PR", code: 1, want: "has no pull request. Run oversire review ready --key APP-1 first.", app: mergeApp("")},
		{name: "closed", prs: []wire.ReviewPR{pr("o/app", 1)}, state: wire.PRClosed, code: 1, want: "is closed", app: mergeApp("")},
		{name: "merge failed", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", wire.CISuccess, true), app: mergeApp("The PR head moved. Run oversire review ready again."), code: 1, want: "The PR head moved", merges: 1},
		{name: "no app at merge", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", wire.CISuccess, true), noApp: true, code: 3},
		{name: "refused", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", wire.CISuccess, true), app: mergeApp("Refused: base branch policy"), code: 4, want: "Refused: base branch policy", merges: 1},
		{name: "CI failed", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: failedRollup(), app: mergeApp(""), code: 5, want: "oversire ci why 7"},
		{name: "CI cancelled", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", wire.CICancelled, true), app: mergeApp(""), code: 5, want: "failed. Nothing is merged"},
		{name: "CI pending", prs: []wire.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", wire.CIRunning, false), app: mergeApp(""), args: []string{"--timeout", "1s"}, code: 6, want: ""},
		{name: "usage", prs: []wire.ReviewPR{pr("o/app", 1)}, args: []string{"--timeout", "0s"}, code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, d := mergeClient(t)
			if !tc.noApp {
				d.app = tc.app
			}
			state := tc.state
			if state == "" {
				state = wire.PROpen
			}
			if len(tc.prs) > 0 {
				d.details["APP-1"] = prDetail("APP-1", state, tc.prs...)
			} else {
				d.details["APP-1"] = prDetail("APP-1", state)
			}
			ci := tc.ci
			d.ci = func(repo, ref string) wire.CIRollup { return ci }
			err := c.dispatch(context.Background(), append([]string{"review", "merge", "APP-1"}, tc.args...))
			if codeOf(err) != tc.code {
				t.Fatalf("exit %d: %v\n%s", codeOf(err), err, out)
			}
			all := out.String()
			if err != nil {
				all += err.Error()
			}
			if !strings.Contains(all, tc.want) {
				t.Fatalf("no %q in\n%s", tc.want, all)
			}
			if got := len(d.callsOf("review.mergePR")); got != tc.merges {
				t.Fatalf("%d merge calls, want %d", got, tc.merges)
			}
			if d.merges != 0 {
				t.Fatal("the daemon merged a PR review locally")
			}
		})
	}
}

func TestMergePRSendsTheCallAndRemovesTheGroup(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = mergeApp("")
	d.details["APP-1"] = prDetail("APP-1", wire.PROpen, pr("o/app", 1))
	d.ci = func(repo, ref string) wire.CIRollup { return rollup(repo, wire.CISuccess, true) }
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--remove-group"}); err != nil {
		t.Fatal(err)
	}
	a := d.callsOf("review.mergePR")[0]
	caller, _ := a["caller"].(map[string]any)
	if a["key"] != "APP-1" || a["repo"] != "o/app" || a["number"] != float64(1) || a["headSha"] != "abcapp" || caller["harnessSession"] != "h1" {
		t.Fatalf("%v", a)
	}
	u := d.updates["APP-1"]
	if !u.Cleanup || len(u.PRs) != 1 || u.PRs[0].State != wire.PRMerged {
		t.Fatalf("%+v", u)
	}
	for _, want := range []string{"APP-1 is merged on GitHub.", "PR #1  merged", "The group is removed.", "OverSire sets APP-1 to Done."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	// Without --remove-group the daemon hears nothing.
	d.updates = map[string]wire.PRUpdate{}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--json"}); err != nil {
		t.Fatal(err)
	}
	var res prMergeResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || !res.Merged || len(d.updates) != 0 {
		t.Fatal(err, out)
	}
}

func TestMergePRCIOnly(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = mergeApp("")
	d.details["APP-1"] = prDetail("APP-1", wire.PROpen, pr("o/app", 5))
	d.ci = func(repo, ref string) wire.CIRollup { return rollup(repo, wire.CISuccess, true) }
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--ci-only"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "CI passed. A person merges PR #5 on GitHub.") || len(d.callsOf("review.mergePR")) != 0 {
		t.Fatal(out)
	}
	// A local review has no --ci-only.
	delete(d.details, "APP-1")
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--ci-only"})
	if codeOf(err) != 2 {
		t.Fatal(err)
	}
}

func TestMergePRSubItems(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = mergeApp("")
	d.details["APP-7"] = prDetail("APP-7", wire.PROpen, pr("o/app", 4), pr("o/lib", 2))
	d.details["APP-1"] = prDetail("APP-1", wire.PROpen, pr("o/app", 5))
	d.folded["APP-1"] = wire.ReviewDetail{Summary: wire.ReviewSummary{Key: "APP-1", Parts: []wire.ReviewPart{
		{Key: "APP-7", State: wire.ReviewReadyState}, {Key: "APP-9", State: wire.ReviewMerged}, {Key: "APP-1", State: wire.ReviewReadyState}}}}
	d.ci = func(repo, ref string) wire.CIRollup { return rollup(repo, wire.CISuccess, true) }
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--sub-items"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// All CI waits come first. The merge order is the sub-item first, and lib before app (review.order).
	var got []string
	for _, e := range d.events {
		if strings.HasPrefix(e, "ci ") {
			got = append(got, e)
		}
		if e == "review.mergePR" {
			got = append(got, "merge")
		}
	}
	want := []string{"ci o/lib #2", "ci o/app #4", "ci o/app #5", "merge", "merge", "merge"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	merged := d.callsOf("review.mergePR")
	if merged[0]["repo"] != "o/lib" || merged[1]["repo"] != "o/app" || merged[1]["key"] != "APP-7" || merged[2]["key"] != "APP-1" {
		t.Fatalf("%v", merged)
	}

	// A failed CI on the last PR stops everything: nothing is merged.
	d.mu.Lock()
	d.calls, d.events = nil, nil
	d.mu.Unlock()
	d.ci = func(repo, ref string) wire.CIRollup {
		if ref == "#5" {
			return failedRollup()
		}
		return rollup(repo, wire.CISuccess, true)
	}
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--sub-items"})
	if codeOf(err) != 5 || len(d.callsOf("review.mergePR")) != 0 {
		t.Fatal(err)
	}
}

func TestMergePRUntrackedRepo(t *testing.T) {
	c, _, d := mergeClient(t)
	d.app = mergeApp("")
	d.details["APP-1"] = prDetail("APP-1", wire.PROpen, pr("o/x", 1))
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if codeOf(err) != 1 || !strings.Contains(err.Error(), "Track o/x in Settings › Projects and repos › Repos.") || len(d.callsOf("review.mergePR")) != 0 {
		t.Fatal(err)
	}
}

// With no PR record, the app decides. A local review merges through the daemon as before.
func TestMergeLocalWhenAppSaysLocal(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = modeAnswer("local")
	d.details["APP-1"] = wire.ReviewDetail{Summary: wire.ReviewSummary{Key: "APP-1", Kind: wire.ReviewCode}}
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if d.merges != 1 || !strings.Contains(out.String(), "APP-1 is merged. Nothing is pushed.") {
		t.Fatal(out)
	}
	// An app that says pr, and a review with no PRs: exit 1.
	d.app = modeAnswer("pr")
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if codeOf(err) != 1 || !strings.Contains(err.Error(), "Run oversire review ready") || d.merges != 1 {
		t.Fatal(err)
	}
}
