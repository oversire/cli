package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/settings"
)

// prDaemon is a fake daemon for the pull request mode: the actions, the review routes and the CI wait.
type prDaemon struct {
	t       *testing.T
	mu      sync.Mutex
	app     func(appCall) app.AppCallResult // nil: no app answers
	actions map[string]app.AppCallResult    // the actions that the daemon runs
	details map[string]review.ReviewDetail
	folded  map[string]review.ReviewDetail // the answer with fold=1
	ci      func(repo, ref string) checks.CIRollup
	noPR    map[string]bool                  // refs that the CI wait answers with "OverSire has no PR"
	readyAt func(w http.ResponseWriter) bool // answers the ready route itself; true is done
	calls   []appCall
	events  []string
	ready   []review.ReviewReady
	updates map[string]review.PRUpdate
	merges  int
}

func newPRDaemon(t *testing.T, c *cli) *prDaemon {
	t.Helper()
	old := waitFloor
	waitFloor = 5 * time.Millisecond
	t.Cleanup(func() { waitFloor = old })
	prSettle = 0
	d := &prDaemon{t: t, details: map[string]review.ReviewDetail{}, folded: map[string]review.ReviewDetail{}, updates: map[string]review.PRUpdate{}}
	mux := http.NewServeMux()
	fail := func(w http.ResponseWriter, code int, msg string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
	mux.HandleFunc("POST /v1/actions/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in app.ActionRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		d.mu.Lock()
		defer d.mu.Unlock()
		id := r.PathValue("id")
		if res, ok := d.actions[id]; ok {
			d.events = append(d.events, id)
			_ = json.NewEncoder(w).Encode(res)
			return
		}
		if d.app == nil {
			fail(w, http.StatusServiceUnavailable, "No app.")
			return
		}
		call := appCall{ID: "a-1", Action: id, Args: in.Args, Agent: in.Agent, Command: in.Command}
		d.calls = append(d.calls, call)
		d.events = append(d.events, id)
		res := d.app(call)
		res.ID = call.ID
		_ = json.NewEncoder(w).Encode(res)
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
		_ = json.NewEncoder(w).Encode(det)
	})
	mux.HandleFunc("POST /v1/reviews/{key}/ready", func(w http.ResponseWriter, r *http.Request) {
		var rd review.ReviewReady
		_ = json.NewDecoder(r.Body).Decode(&rd)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.ready = append(d.ready, rd)
		d.events = append(d.events, "ready")
		if d.readyAt != nil && d.readyAt(w) {
			return
		}
		_ = json.NewEncoder(w).Encode(review.ReviewSummary{Key: r.PathValue("key"), Kind: review.ReviewCode})
	})
	mux.HandleFunc("PUT /v1/reviews/{key}/prs", func(w http.ResponseWriter, r *http.Request) {
		var u review.PRUpdate
		_ = json.NewDecoder(r.Body).Decode(&u)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.updates[r.PathValue("key")] = u
		_ = json.NewEncoder(w).Encode(review.PRUpdateResult{Key: r.PathValue("key"), Merged: true, Removed: u.Cleanup})
	})
	mux.HandleFunc("POST /v1/reviews/{key}/merge", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.merges++
		_ = json.NewEncoder(w).Encode(review.MergeResult{Merged: true})
	})
	mux.HandleFunc("GET /v1/ci/wait", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		d.mu.Lock()
		d.events = append(d.events, "ci "+q.Get("repo")+" "+q.Get("ref"))
		f, unknown := d.ci, d.noPR[q.Get("ref")]
		d.mu.Unlock()
		if unknown {
			fail(w, http.StatusNotFound, "OverSire has no PR "+q.Get("ref")+" in "+q.Get("repo")+".")
			return
		}
		if f == nil {
			fail(w, http.StatusNotFound, "OverSire does not track "+q.Get("repo")+". Add the repo in Settings › Code hosts.")
			return
		}
		_ = json.NewEncoder(w).Encode(f(q.Get("repo"), q.Get("ref")))
	})
	mux.HandleFunc("POST /v1/ci/watches", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{}")) })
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
			_ = json.Unmarshal(c.Args, &m)
			out = append(out, m)
		}
	}
	return out
}

func appOK(summary string, data any) app.AppCallResult {
	b, _ := json.Marshal(data)
	return app.AppCallResult{Status: app.AppCallOK, Summary: summary, Data: b}
}

func rollup(repo string, state checks.CIRollupState, done bool) checks.CIRollup {
	return checks.CIRollup{Repo: repo, Ref: "#1", State: state, Done: done, Rev: string(state), Runs: []checks.CIRunView{}, Checks: []checks.CICheck{}}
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

func modeAnswer(effective string) func(appCall) app.AppCallResult {
	return func(call appCall) app.AppCallResult {
		switch call.Action {
		case "project.review":
			return appOK("line", settings.ProjectReview{Project: "APP", Mode: "auto", Effective: effective, Merge: "squash", ShipMerges: true, Cleanup: true,
				Repos: []settings.ProjectReviewRepo{{Folder: "app", Repo: "o/app", Base: "main", GithubDefault: "main"}}, Line: "line"})
		case "item.get":
			return appOK("ok", map[string]string{"title": "Add N"})
		case "review.openPR":
			var a map[string]any
			_ = json.Unmarshal(call.Args, &a)
			return appOK("opened", review.ReviewPR{Repo: "o/app", Folder: "app", Number: 7, URL: "https://github.com/o/app/pull/7",
				Branch: a["branch"].(string), Base: "main", HeadSHA: a["headSha"].(string), State: review.PROpen})
		}
		return app.AppCallResult{Status: app.AppCallFailed, Summary: "unexpected " + call.Action}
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

// OVERSIRE-644: after a merge that stopped part way, the app gives the merged PR of a repo.
func TestReadyPRSaysMergedAlready(t *testing.T) {
	c, out, _ := testCLI(t, "")
	d := newPRDaemon(t, c)
	base := modeAnswer("pr")
	d.app = func(call appCall) app.AppCallResult {
		if call.Action != "review.openPR" {
			return base(call)
		}
		var a map[string]any
		_ = json.Unmarshal(call.Args, &a)
		return appOK("PR #7 of o/app is merged already.", review.ReviewPR{Repo: "o/app", Folder: "app", Number: 7, URL: "https://github.com/o/app/pull/7",
			Branch: a["branch"].(string), Base: "main", HeadSHA: a["headSha"].(string), State: review.PRMerged})
	}
	_, wt, _ := prSetup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--note", "Adds N."}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "PR #7 of o/app is merged already.\n") || strings.Contains(out.String(), "is open") {
		t.Fatal(out)
	}
	if len(d.ready) != 1 || d.ready[0].PRs[0].State != review.PRMerged {
		t.Fatalf("%+v", d.ready)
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
	if len(d.ready) != 1 || d.ready[0].Mode != review.ReviewModePR || len(d.ready[0].PRs) != 1 || d.ready[0].PRs[0].Number != 7 {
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
	_ = os.WriteFile(bf, []byte("My body\n"), 0o644)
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
	d.app = func(call appCall) app.AppCallResult {
		if call.Action == "review.openPR" {
			return app.AppCallResult{Status: app.AppCallNotAllowed, Summary: "Add o/app in Project settings › Links › GitHub, or run: oversire project links APP --add o/app"}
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
		_, _ = w.Write([]byte(`{"error":"The body is not valid JSON: json: unknown field \"mode\""}`))
		return true
	}
	err = c.dispatch(context.Background(), []string{"review", "ready"})
	if err == nil || !strings.Contains(err.Error(), "Run oversire update") {
		t.Fatal(err)
	}
}

func prDetail(key string, state review.PRState, prs ...review.ReviewPR) review.ReviewDetail {
	for i := range prs {
		prs[i].State = state
	}
	return review.ReviewDetail{Summary: review.ReviewSummary{Key: key, Kind: review.ReviewCode, Mode: review.ReviewModePR, PRs: prs}}
}

func pr(repo string, n int) review.ReviewPR {
	_, name, _ := strings.Cut(repo, "/")
	return review.ReviewPR{Repo: repo, Folder: name, Number: n, URL: "https://github.com/" + repo + "/pull/" + string(rune('0'+n)), Branch: "app-1", Base: "main", HeadSHA: "abc" + name}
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

func mergeApp(refuse string) func(appCall) app.AppCallResult {
	return func(call appCall) app.AppCallResult {
		if call.Action == "review.mergePR" && refuse != "" {
			return app.AppCallResult{Status: app.AppCallFailed, Summary: refuse}
		}
		if call.Action == "review.mergePR" {
			return appOK("merged", nil)
		}
		return app.AppCallResult{Status: app.AppCallFailed, Summary: "no app data"}
	}
}

func TestMergePRExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prs     []review.ReviewPR
		state   review.PRState
		ci      checks.CIRollup
		app     func(appCall) app.AppCallResult
		args    []string
		code    int
		want    string
		merges  int
		skipCI  bool
		noApp   bool
		noRepos bool
	}{
		{name: "merged", prs: []review.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", checks.CISuccess, true), app: mergeApp(""), want: "APP-1 is merged on GitHub.", merges: 1},
		{name: "no CI run", prs: []review.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", checks.CINone, true), app: mergeApp(""), want: "counts as passed", merges: 1},
		{name: "no PR", code: 1, want: "has no pull request. Run oversire review ready --key APP-1 first.", app: mergeApp("")},
		{name: "closed", prs: []review.ReviewPR{pr("o/app", 1)}, state: review.PRClosed, code: 1, want: "is closed", app: mergeApp("")},
		{name: "merge failed", prs: []review.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", checks.CISuccess, true), app: mergeApp("The PR head moved. Run oversire review ready again."), code: 1, want: "The PR head moved", merges: 1},
		{name: "no app at merge", prs: []review.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", checks.CISuccess, true), noApp: true, code: 3},
		{name: "refused", prs: []review.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", checks.CISuccess, true), app: mergeApp("Refused: base branch policy"), code: 4, want: "Refused: base branch policy", merges: 1},
		{name: "CI failed", prs: []review.ReviewPR{pr("o/app", 1)}, ci: failedRollup(), app: mergeApp(""), code: 5, want: "oversire ci why 7"},
		{name: "CI job failed", prs: []review.ReviewPR{pr("o/app", 1)}, ci: jobFailedRollup(), app: mergeApp(""), code: 5, want: "Find the cause: oversire ci logs 71 --repo o/app"},
		{name: "CI cancelled", prs: []review.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", checks.CICancelled, true), app: mergeApp(""), code: 5, want: "failed. Nothing is merged"},
		{name: "CI pending", prs: []review.ReviewPR{pr("o/app", 1)}, ci: rollup("o/app", checks.CIRunning, false), app: mergeApp(""), args: []string{"--timeout", "1s"}, code: 6, want: ""},
		{name: "usage", prs: []review.ReviewPR{pr("o/app", 1)}, args: []string{"--timeout", "0s"}, code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, d := mergeClient(t)
			if !tc.noApp {
				d.app = tc.app
			}
			state := tc.state
			if state == "" {
				state = review.PROpen
			}
			if len(tc.prs) > 0 {
				d.details["APP-1"] = prDetail("APP-1", state, tc.prs...)
			} else {
				d.details["APP-1"] = prDetail("APP-1", state)
			}
			ci := tc.ci
			d.ci = func(repo, ref string) checks.CIRollup { return ci }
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
	d.details["APP-1"] = prDetail("APP-1", review.PROpen, pr("o/app", 1))
	d.ci = func(repo, ref string) checks.CIRollup { return rollup(repo, checks.CISuccess, true) }
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--remove-group"}); err != nil {
		t.Fatal(err)
	}
	a := d.callsOf("review.mergePR")[0]
	caller, _ := a["caller"].(map[string]any)
	if a["key"] != "APP-1" || a["repo"] != "o/app" || a["number"] != float64(1) || a["headSha"] != "abcapp" || caller["harnessSession"] != "h1" {
		t.Fatalf("%v", a)
	}
	u := d.updates["APP-1"]
	if !u.Cleanup || len(u.PRs) != 1 || u.PRs[0].State != review.PRMerged {
		t.Fatalf("%+v", u)
	}
	for _, want := range []string{"APP-1 is merged on GitHub.", "PR #1  merged", "The group is removed.", "OverSire sets APP-1 to Done."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	// Without --remove-group the daemon hears nothing.
	d.updates = map[string]review.PRUpdate{}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--json"}); err != nil {
		t.Fatal(err)
	}
	var res prMergeResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || !res.Merged || len(d.updates) != 0 {
		t.Fatal(err, out)
	}
}

// The daemon runs review.mergePR itself (OVERSIRE-1269).
func TestMergePRWithNoApp(t *testing.T) {
	c, out, d := mergeClient(t)
	d.actions = map[string]app.AppCallResult{"review.mergePR": appOK("merged", nil)}
	d.details["APP-1"] = prDetail("APP-1", review.PROpen, pr("o/app", 1))
	d.ci = func(repo, ref string) checks.CIRollup { return rollup(repo, checks.CISuccess, true) }
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "APP-1 is merged on GitHub.") || !slices.Contains(d.events, "review.mergePR") {
		t.Fatal(out, d.events)
	}
}

func TestMergePRCIOnly(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = mergeApp("")
	d.details["APP-1"] = prDetail("APP-1", review.PROpen, pr("o/app", 5))
	d.ci = func(repo, ref string) checks.CIRollup { return rollup(repo, checks.CISuccess, true) }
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
	d.details["APP-7"] = prDetail("APP-7", review.PROpen, pr("o/app", 4), pr("o/lib", 2))
	d.details["APP-1"] = prDetail("APP-1", review.PROpen, pr("o/app", 5))
	d.folded["APP-1"] = review.ReviewDetail{Summary: review.ReviewSummary{Key: "APP-1", Parts: []review.ReviewPart{
		{Key: "APP-7", State: review.ReviewReadyState}, {Key: "APP-9", State: review.ReviewMerged}, {Key: "APP-1", State: review.ReviewReadyState}}}}
	d.ci = func(repo, ref string) checks.CIRollup { return rollup(repo, checks.CISuccess, true) }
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
	d.ci = func(repo, ref string) checks.CIRollup {
		if ref == "#5" {
			return failedRollup()
		}
		return rollup(repo, checks.CISuccess, true)
	}
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--sub-items"})
	if codeOf(err) != 5 || len(d.callsOf("review.mergePR")) != 0 {
		t.Fatal(err)
	}
}

func TestMergePRUntrackedRepo(t *testing.T) {
	c, _, d := mergeClient(t)
	d.app = mergeApp("")
	d.details["APP-1"] = prDetail("APP-1", review.PROpen, pr("o/x", 1))
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if codeOf(err) != 1 || !strings.Contains(err.Error(), "Track o/x in Settings › Projects and repos › Repos.") || len(d.callsOf("review.mergePR")) != 0 {
		t.Fatal(err)
	}
}

// With no PR record, the app decides. A local review merges through the daemon as before.
func TestMergeLocalWhenAppSaysLocal(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = modeAnswer("local")
	d.details["APP-1"] = review.ReviewDetail{Summary: review.ReviewSummary{Key: "APP-1", Kind: review.ReviewCode}}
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

// pushOrigin adds a commit to main of the bare origin through a second clone. It does not fetch in the primary.
func pushOrigin(t *testing.T, origin, file string) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "clone")
	gitOut(t, origin, "clone", "-q", "-b", "main", origin, clone)
	if err := os.WriteFile(filepath.Join(clone, file), []byte("from origin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, clone, "add", "-A")
	gitOut(t, clone, "commit", "-q", "-m", "Other item")
	gitOut(t, clone, "push", "-q", "origin", "HEAD:main")
}

func TestReadyPRFetchesBase(t *testing.T) {
	c, _, _ := testCLI(t, "")
	d := newPRDaemon(t, c)
	d.app = modeAnswer("pr")
	root, wt, origin := prSetup(t)
	c.wd = wt
	pushOrigin(t, origin, "other.txt")
	app := filepath.Join(root, "app")
	if gitOut(t, app, "rev-parse", "origin/main") == gitOut(t, origin, "rev-parse", "main") {
		t.Fatal("the setup has no new commit")
	}
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	if got, want := gitOut(t, app, "rev-parse", "refs/remotes/origin/main"), gitOut(t, origin, "rev-parse", "main"); got != want {
		t.Fatalf("origin/main is %s, want %s", got, want)
	}

	// A failed fetch does not stop the hand-off.
	c2, out, _ := testCLI(t, "")
	d2 := newPRDaemon(t, c2)
	d2.app = modeAnswer("pr")
	errOut := &bytes.Buffer{}
	c2.errOut = errOut
	c2.wd = wt
	c2.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if args[0] == "fetch" {
			return "", errors.New("the network is down")
		}
		return runGit(ctx, dir, args...)
	}
	if err := c2.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errOut.String(), "Cannot fetch origin/main of app: the network is down.") || !strings.Contains(out.String(), "PR #7 is open") || len(d2.ready) != 1 {
		t.Fatalf("%s | %s", errOut, out)
	}
}

func TestCheckedOutAt(t *testing.T) {
	sample := "worktree /r/app\nHEAD aaa\nbranch refs/heads/dev\n\n" +
		"worktree /r/.wt/x/app\nHEAD bbb\nbranch refs/heads/main\n\n" +
		"worktree /r/.wt/y/app\nHEAD ccc\ndetached\n\n" +
		"worktree /r/bare.git\nbare\n"
	for base, want := range map[string]string{"main": "/r/.wt/x/app", "dev": "/r/app", "other": ""} {
		if got := checkedOutAt(sample, base); got != want {
			t.Errorf("%s: got %q, want %q", base, got, want)
		}
	}
	if got := checkedOutAt("worktree /r/app\nHEAD aaa\ndetached\n", "main"); got != "" {
		t.Errorf("detached: %q", got)
	}
}

func TestSyncBase(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, root, origin string) // after the first push, before the new origin commit
		push   bool                                    // a new commit on origin main
		result string
		reason string
		check  func(t *testing.T, root, origin string)
	}{
		{name: "checked out with local edits", push: true, result: "updated",
			setup: func(t *testing.T, root, origin string) {
				app := filepath.Join(root, "app")
				_ = os.WriteFile(filepath.Join(app, "tracked.txt"), []byte("edited\n"), 0o644)
				_ = os.WriteFile(filepath.Join(app, "untracked.txt"), []byte("mine\n"), 0o644)
			},
			check: func(t *testing.T, root, origin string) {
				app := filepath.Join(root, "app")
				for f, want := range map[string]string{"tracked.txt": "edited\n", "untracked.txt": "mine\n", "other.txt": "from origin\n"} {
					if b, _ := os.ReadFile(filepath.Join(app, f)); string(b) != want {
						t.Errorf("%s is %q", f, b)
					}
				}
			}},
		{name: "not checked out", push: true, result: "updated",
			setup: func(t *testing.T, root, origin string) {
				gitOut(t, filepath.Join(root, "app"), "checkout", "-q", "-b", "dev")
			}},
		{name: "checked out in a linked worktree", push: true, result: "updated",
			setup: func(t *testing.T, root, origin string) {
				app := filepath.Join(root, "app")
				gitOut(t, app, "checkout", "-q", "-b", "dev")
				gitOut(t, app, "worktree", "add", "-q", filepath.Join(root, "mainwt"), "main")
			},
			check: func(t *testing.T, root, origin string) {
				if _, err := os.Stat(filepath.Join(root, "mainwt", "other.txt")); err != nil {
					t.Error("the fast-forward did not run in the linked worktree")
				}
			}},
		{name: "diverged", push: true, result: "skipped", reason: "it has commits that origin/main does not have",
			setup: func(t *testing.T, root, origin string) {
				gitOut(t, filepath.Join(root, "app"), "commit", "-q", "--allow-empty", "-m", "Local only")
			}},
		{name: "ahead only", result: "skipped", reason: "it has commits that origin/main does not have",
			setup: func(t *testing.T, root, origin string) {
				gitOut(t, filepath.Join(root, "app"), "commit", "-q", "--allow-empty", "-m", "Local only")
			}},
		{name: "an untracked file in the way", push: true, result: "skipped", reason: "git stopped the fast-forward",
			setup: func(t *testing.T, root, origin string) {
				_ = os.WriteFile(filepath.Join(root, "app", "other.txt"), []byte("mine\n"), 0o644)
			},
			check: func(t *testing.T, root, origin string) {
				if b, _ := os.ReadFile(filepath.Join(root, "app", "other.txt")); string(b) != "mine\n" {
					t.Errorf("the file is %q", b)
				}
			}},
		{name: "already equal", result: "current"},
		{name: "origin unreachable", result: "skipped", reason: "the fetch failed",
			setup: func(t *testing.T, root, origin string) {
				gitOut(t, filepath.Join(root, "app"), "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
			}},
		{name: "no local base", result: "skipped", reason: "there is no local main",
			setup: func(t *testing.T, root, origin string) {
				app := filepath.Join(root, "app")
				gitOut(t, app, "checkout", "-q", "-b", "dev")
				gitOut(t, app, "branch", "-D", "main")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := testCLI(t, "")
			root, _, origin := prSetup(t)
			app := filepath.Join(root, "app")
			_ = os.WriteFile(filepath.Join(app, "tracked.txt"), []byte("tracked\n"), 0o644)
			gitOut(t, app, "add", "-A")
			gitOut(t, app, "commit", "-q", "-m", "Track a file")
			gitOut(t, app, "push", "-q", "origin", "main")
			if tc.push {
				pushOrigin(t, origin, "other.txt")
			}
			if tc.setup != nil {
				tc.setup(t, root, origin)
			}
			before, hasMain := "", false
			if out, err := runGit(context.Background(), app, "rev-parse", "--verify", "--quiet", "refs/heads/main"); err == nil {
				before, hasMain = out, true
			}
			res := c.syncBase(context.Background(), "app", app, "main")
			if res.Result != tc.result || !strings.Contains(res.Reason, tc.reason) || res.Repo != "app" || res.Base != "main" {
				t.Fatalf("%+v", res)
			}
			switch tc.result {
			case "updated":
				if got, want := gitOut(t, app, "rev-parse", "main"), gitOut(t, origin, "rev-parse", "main"); got != want || !strings.HasPrefix(got, res.Head) || res.Head == "" {
					t.Fatalf("main is %s, origin %s, head %q", got, want, res.Head)
				}
			case "skipped":
				if hasMain && gitOut(t, app, "rev-parse", "main") != before {
					t.Fatal("a skip moved main")
				}
			}
			if tc.check != nil {
				tc.check(t, root, origin)
			}
		})
	}
}

func TestMergePRUpdatesLocalBase(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = mergeApp("")
	d.ci = func(repo, ref string) checks.CIRollup { return rollup(repo, checks.CISuccess, true) }
	root, _, origin := prSetup(t)
	app := filepath.Join(root, "app")
	detail := prDetail("APP-1", review.PROpen, pr("o/app", 1))
	detail.Summary.Root = root
	d.details["APP-1"] = detail
	pushOrigin(t, origin, "other.txt")
	old := gitOut(t, app, "rev-parse", "main")

	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--json"}); err != nil {
		t.Fatal(err)
	}
	var res prMergeResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Bases) != 1 || res.Bases[0].Result != "updated" || res.Bases[0].Repo != "app" {
		t.Fatalf("%v %s", err, out)
	}
	if gitOut(t, app, "rev-parse", "main") != gitOut(t, origin, "rev-parse", "main") {
		t.Fatal("main did not move")
	}

	// A second merge finds main up to date. The text output has one line.
	detail.Summary.PRs[0].State = review.PROpen
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Local main of app is up to date.") {
		t.Fatal(out)
	}

	// A text answer for an updated base.
	gitOut(t, app, "reset", "-q", "--hard", old)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Local main of app is now at ") || !strings.Contains(out.String(), "(fast-forward).") {
		t.Fatal(out)
	}

	// A failed merge fetches nothing.
	pushOrigin(t, origin, "third.txt")
	remote := gitOut(t, app, "rev-parse", "refs/remotes/origin/main")
	d.app = mergeApp("The PR head moved.")
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--json"}); err == nil {
		t.Fatal("the merge must fail")
	}
	var failed prMergeResult
	if err := json.Unmarshal(out.Bytes(), &failed); err != nil || len(failed.Bases) != 0 || gitOut(t, app, "rev-parse", "refs/remotes/origin/main") != remote {
		t.Fatalf("%v %s", err, out)
	}
}

func TestMergePRWaitsOnHeadSHAWhenThePRIsUnknown(t *testing.T) {
	c, out, d := mergeClient(t)
	d.app = mergeApp("")
	d.details["APP-1"] = prDetail("APP-1", review.PROpen, pr("o/app", 1))
	d.ci = func(repo, ref string) checks.CIRollup { return rollup(repo, checks.CISuccess, true) }
	d.noPR = map[string]bool{"#1": true}
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var cis []string
	for _, e := range d.events {
		if strings.HasPrefix(e, "ci ") {
			cis = append(cis, e)
		}
	}
	if strings.Join(cis, "|") != "ci o/app #1|ci o/app abcapp" || len(d.callsOf("review.mergePR")) != 1 {
		t.Fatalf("%v", cis)
	}
	if !strings.Contains(out.String(), "OverSire has no PR #1 of o/app yet. Wait for CI of its head commit abcapp.") {
		t.Fatal(out)
	}

	// The fallback maps a failed CI as before.
	d.mu.Lock()
	d.calls, d.events = nil, nil
	d.mu.Unlock()
	d.ci = func(repo, ref string) checks.CIRollup {
		if ref == "abcapp" {
			return failedRollup()
		}
		return rollup(repo, checks.CISuccess, true)
	}
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if codeOf(err) != 5 || len(d.callsOf("review.mergePR")) != 0 {
		t.Fatal(err)
	}

	// Another 404 text does not fall back.
	d.mu.Lock()
	d.events = nil
	d.noPR = nil
	d.ci = nil
	d.mu.Unlock()
	err = c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if err == nil || strings.Contains(strings.Join(d.events, "|"), "abcapp") {
		t.Fatalf("%v %v", err, d.events)
	}
}

func TestNoPR(t *testing.T) {
	for msg, want := range map[string]bool{"OverSire has no PR #4 in o/app.": true, "OverSire does not track o/app.": false, "No review.": false} {
		if got := noPR(&daemonError{Status: http.StatusNotFound, Msg: msg}); got != want {
			t.Errorf("%q: %v", msg, got)
		}
	}
	if noPR(&daemonError{Status: http.StatusBadGateway, Msg: "OverSire has no PR #4"}) || noPR(fmt.Errorf("x")) || noPR(nil) {
		t.Error("only a 404 daemon error counts")
	}
}
