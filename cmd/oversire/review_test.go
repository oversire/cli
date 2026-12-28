package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/review"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/notify"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
)

type noRepos struct{}

func (noRepos) Repos(context.Context) session.DaemonReposPage { return session.DaemonReposPage{} }

// reviewDaemon runs a real server with the review engine on a free loopback port, and points the config of c at it.
// The daemon knows no roots: the hand-off names them.
func reviewDaemon(t *testing.T, c *cli) (*session.Book, <-chan review.ReviewEvent) {
	t.Helper()
	return reviewDaemonWith(t, c, nil)
}

// reviewDaemonWith is reviewDaemon with the worktree bindings x. x can be nil.
func reviewDaemonWith(t *testing.T, c *cli, x *binding.Index) (*session.Book, <-chan review.ReviewEvent) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	off := false
	cfg := config.ServeConfig{Port: port, Tailscale: &off}
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg}); err != nil {
		t.Fatal(err)
	}
	events := vendors.NewHints(10)
	book := session.NewBook("mbp", events, nil)
	info := func() notify.DaemonInfo {
		return notify.DaemonInfo{Machine: "mbp", Version: "test", Contract: fleet.DaemonContract, Features: []string{fleet.FeatureLinks}}
	}
	srv := webserver.NewServer(cfg, info, nil, events, book, nil)
	srv.Log = c.log
	srv.Web = func() string { return "http://mbp:7690" }
	_, db := usagetest.OpenCore(t, nil)
	deps := review.Deps{Store: review.NewStore(db), Git: review.NewGit(proc.Local{}),
		Repos: noRepos{}, Sessions: book, Launcher: &bookLauncher{book: book}, Picker: onePicker{}, Machine: "mbp",
		Notify: func(ev review.ReviewEvent) { srv.NotifyShim(ev) }}
	if x != nil {
		deps.Bindings = x
		srv.Handle(webserver.NewBindingRoutes(x).Routes()...)
	}
	engine := review.NewEngine(deps)
	engine.Log = c.log
	machines := fleet.NewRoster(filepath.Join(t.TempDir(), "group.json"), &memSecrets{m: map[string]string{}}, peer.New(http.DefaultClient), nil)
	srv.Handle(webserver.NewReviewRoutes(engine, webserver.ReviewDeps{Machines: machines}).Routes()...)
	srv.Handle(spansFor(c).route())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	var conn *websocket.Conn
	for i := 0; ; i++ {
		dctx, dcancel := context.WithTimeout(ctx, time.Second)
		conn, _, err = websocket.Dial(dctx, "ws://127.0.0.1:"+strconv.Itoa(port)+"/v1/connect", nil)
		dcancel()
		if err == nil {
			break
		}
		if i == 50 {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The pong tells that the daemon knows this socket. A frame before that does not come.
	if err := conn.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(ctx); err != nil || string(data) != "pong" {
		t.Fatalf("%q %v", data, err)
	}
	out := make(chan review.ReviewEvent, 64)
	go func() {
		defer close(out)
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var ev review.ReviewEvent
			if json.Unmarshal(data, &ev) == nil && ev.Type == "review" {
				out <- ev
			}
		}
	}()
	t.Cleanup(func() { _ = conn.CloseNow() })
	return book, out
}

// gitGroup makes <root>/app on main and the group <root>/.wt/app-1 with one commit.
func gitGroup(t *testing.T) (root, wt string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(k+"_NAME", "t")
		t.Setenv(k+"_EMAIL", "t@t")
	}
	root, _ = filepath.EvalSymlinks(t.TempDir())
	app := filepath.Join(root, "app")
	wt = filepath.Join(root, ".wt", "app-1", "app")
	run := func(dir string, args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	run(root, "init", "-q", "-b", "main", app)
	run(app, "commit", "-q", "--allow-empty", "-m", "init")
	run(app, "worktree", "add", "-q", "-b", "app-1", wt, "main")
	_ = os.WriteFile(filepath.Join(wt, "n.go"), []byte("package app\n\nfunc N() {}\n"), 0o644)
	run(wt, "add", "-A")
	run(wt, "commit", "-q", "-m", "Add N")
	return root, wt
}

func awaitReview(t *testing.T, frames <-chan review.ReviewEvent, event string) review.ReviewEvent {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-frames:
			if !ok {
				t.Fatal("the socket closed")
			}
			if ev.Event == event {
				return ev
			}
		case <-timeout:
			t.Fatal("no frame", event)
		}
	}
}

func TestReviewReadyAndReply(t *testing.T) {
	c, out, _ := testCLI(t, "")
	_, frames := reviewDaemon(t, c)
	root, wt := gitGroup(t)
	ctx := context.Background()
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.dispatch(ctx, append([]string{"review"}, args...)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return strings.TrimSpace(out.String())
	}

	// In the worktree, the group gives the key and the root.
	c.wd = wt
	if s := run("ready", "--note", "Adds N."); s != "Review of APP-1 is ready. The user reviews it in OverSire. Do not merge.\n"+
		"App link: oversire://item/APP-1/changes\nWeb link: http://mbp:7690/go/item/APP-1/changes (⌘-click)" {
		t.Fatal(s)
	}
	ev := awaitReview(t, frames, review.EventReviewReady)
	if ev != (review.ReviewEvent{Type: "review", Event: review.EventReviewReady, Key: "APP-1", Kind: review.ReviewCode, Machine: "mbp"}) {
		t.Fatalf("%+v", ev)
	}
	if s := run("ls"); !strings.Contains(s, "APP-1") || !strings.Contains(s, "Add N") {
		t.Fatal(s)
	}

	// The user comments and submits. The session ended and no agent is known: the round keeps the error.
	d, _ := c.daemonClient()
	var cm review.ReviewComment
	if err := d.call(ctx, "POST", "/v1/reviews/APP-1/comments", review.CommentDraft{Anchor: review.Anchor{Repo: "app", Path: "n.go", Line: 3}, Text: "Rename N."}, &cm); err != nil {
		t.Fatal(err)
	}
	var round review.ReviewRound
	if err := d.call(ctx, "POST", "/v1/reviews/APP-1/submit", review.SubmitReview{Verdict: review.VerdictRequestChanges, Launch: &session.AgentLaunch{CLI: "claude"}}, &round); err != nil {
		t.Fatal(err)
	}
	if round.Delivery != review.DeliveryNewSession || round.Session == "" {
		t.Fatalf("%+v", round)
	}

	// --key wins over the working folder: from the root, with --kind code.
	c.wd = root
	s := run("ready", "--key", "APP-1", "--kind", "code", "--note", "Renamed.")
	if !strings.Contains(s, "1 comments have no answer") || !strings.Contains(s, "oversire review reply --key APP-1 "+cm.ID) {
		t.Fatal(s)
	}
	// From a folder outside the group, the reply finds the review of the comment.
	c.wd = t.TempDir()
	if s := run("reply", cm.ID, "Renamed", "to", "New."); s != "Comment "+cm.ID+" of APP-1: answered." {
		t.Fatal(s)
	}
	var det review.ReviewDetail
	_ = d.call(ctx, "GET", "/v1/reviews/APP-1", nil, &det)
	if det.Comments[0].Reply != "Renamed to New." || det.Comments[0].State != review.CommentAnswered {
		t.Fatalf("%+v", det.Comments)
	}
	if err := c.dispatch(ctx, []string{"review", "reply", "--key", "APP-1", "c_00000000", "x"}); err == nil || !strings.Contains(err.Error(), "no comment c_00000000") {
		t.Fatal(err)
	}
}

func TestReviewReadyKeyFromBinding(t *testing.T) {
	c, out, _ := testCLI(t, "")
	root, _ := gitGroup(t)
	dir := filepath.Join(root, "quick-fix")
	if b, err := exec.Command("git", "-C", filepath.Join(root, "app"), "worktree", "add", "-q", "-b", "quick-fix", dir, "main").CombinedOutput(); err != nil {
		t.Fatal(string(b))
	}
	_ = os.WriteFile(filepath.Join(dir, "q.go"), []byte("package app\n"), 0o644)
	x := binding.NewIndex("mbp", nil)
	rec, _ := json.Marshal(binding.WorktreeBinding{Key: "APP-7", Machine: "mbp", Root: root, Group: "quick-fix", Parent: "APP-1", Mode: binding.WorktreeOwn, Source: "link"})
	x.Apply([]fleet.StoreOp{{Collection: binding.CollectionWorktreeBindings, ID: "APP-7", Op: fleet.StorePut, Record: rec}})
	_, frames := reviewDaemonWith(t, c, x)

	c.wd = dir
	if err := c.dispatch(context.Background(), []string{"review", "ready", "--note", "Quick fix."}); err != nil {
		t.Fatal(err)
	}
	// The code of a sub-item folds into the review of its parent.
	if s := strings.TrimSpace(out.String()); s != "Review of APP-7 is ready. The user reviews it in OverSire. Do not merge.\n"+
		"App link: oversire://item/APP-1/changes#APP-7\nWeb link: http://mbp:7690/go/item/APP-1/changes?focus=APP-7 (⌘-click)" {
		t.Fatal(s)
	}
	if ev := awaitReview(t, frames, review.EventReviewReady); ev.Key != "APP-7" {
		t.Fatalf("%+v", ev)
	}
}

func TestReviewReadyPlan(t *testing.T) {
	c, out, _ := testCLI(t, "")
	book, frames := reviewDaemon(t, c)
	root := t.TempDir()
	plan := "# Review gate\n\nOne gate for all work.\n\n## Goal\n\nShip it.\n\n```\n## not a heading\n```\n\n## Sub-items\n\n- APP-3: Engine\n- [ ] Routes\n"
	_ = os.MkdirAll(filepath.Join(root, ".oversire", "plans"), 0o755)
	_ = os.WriteFile(filepath.Join(root, ".oversire", "plans", "APP-2.md"), []byte(plan), 0o644)
	c.wd = root
	ctx := context.Background()
	if err := c.dispatch(ctx, []string{"review", "ready", "--key", "APP-2", "--kind", "plan", "--plan", ".oversire/plans/APP-2.md", "--note", "First plan."}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "Plan of APP-2: version 1, 3 blocks.") || !strings.Contains(s, "Review of the plan of APP-2 is ready.") {
		t.Fatal(s)
	}
	awaitReview(t, frames, review.EventReviewReady)
	d, _ := c.daemonClient()
	var det review.ReviewDetail
	if err := d.call(ctx, "GET", "/v1/reviews/APP-2?kind=plan", nil, &det); err != nil {
		t.Fatal(err)
	}
	p := det.Plan
	if p.Title != "Review gate" || p.Root != root || len(p.Blocks) != 3 || p.Blocks[0].ID != "summary" || p.Blocks[2].ID != "sub-items" ||
		!strings.Contains(p.Blocks[1].Markdown, "## not a heading") || det.Summary.Note != "First plan." {
		t.Fatalf("%+v", p)
	}
	if !reflect.DeepEqual(p.Subitems, []review.PlanSubitem{{Key: "APP-3", Title: "Engine"}, {Title: "Routes"}}) {
		t.Fatalf("%+v", p.Subitems)
	}

	// The user asks for changes. The plan session ended, so a new one starts with the key plan:APP-2 in the root.
	var cm review.ReviewComment
	_ = d.call(ctx, "POST", "/v1/reviews/APP-2/comments", review.CommentDraft{Kind: review.ReviewPlan, Anchor: review.Anchor{Block: "goal"}, Text: "Say why."}, &cm)
	var round review.ReviewRound
	if err := d.call(ctx, "POST", "/v1/reviews/APP-2/submit", review.SubmitReview{Kind: review.ReviewPlan, Verdict: review.VerdictRequestChanges,
		Launch: &session.AgentLaunch{CLI: "claude"}}, &round); err != nil {
		t.Fatal(err)
	}
	s, ok := book.Get(round.Session)
	if !ok || s.Key != "plan:APP-2" || !strings.Contains(s.Prompt, "Change the plan in "+root) {
		t.Fatalf("%+v", s)
	}
}

func TestReviewBackfillCommand(t *testing.T) {
	var got []byte
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		gotPath = r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"rows":[{"key":"APP-1","repo":"app","source":"reflog","from":"1234567890","to":"abcdefabcdef","commits":2},` +
			`{"key":"APP-2","source":"none","reason":"No merge."}],"checked":2,"skipped":1}`))
	}))
	defer srv.Close()
	c, out, _ := testCLI(t, "")
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	off := false
	cfg := config.ServeConfig{Port: port, Tailscale: &off}
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg}); err != nil {
		t.Fatal(err)
	}
	if err := c.dispatch(context.Background(), []string{"review", "backfill", "--dry-run", "--json"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "POST /v1/reviews/backfill" || strings.TrimSpace(string(got)) != `{"dryRun":true}` {
		t.Fatalf("%s %s", gotPath, got)
	}
	var res review.BackfillResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Rows) != 2 || res.Checked != 2 || res.Skipped != 1 {
		t.Fatalf("%v %s", err, out)
	}
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "backfill", "--key", "app-1"}); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != `{"key":"APP-1","dryRun":false}` {
		t.Fatalf("%s", got)
	}
	for _, want := range []string{"APP-1  app  reflog  1234567..abcdefa  2", "APP-2  -  none  -  0  No merge.", "Checked 2, skipped 1."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	var e *exitError
	if err := c.dispatch(context.Background(), []string{"review", "backfill", "extra"}); !errors.As(err, &e) || e.code != 2 {
		t.Errorf("extra argument: %v", err)
	}
}

func TestReviewListMergedQuery(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reviews":[],"notPushed":[]}`))
	}))
	defer srv.Close()
	c, _, _ := testCLI(t, "")
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	off := false
	cfg := config.ServeConfig{Port: port, Tailscale: &off}
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg}); err != nil {
		t.Fatal(err)
	}
	if err := c.dispatch(context.Background(), []string{"review", "ls", "--merged"}); err != nil || gotQuery != "merged=1" {
		t.Fatal(err, gotQuery)
	}
}

func TestReviewUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.wd = t.TempDir()
	for _, args := range [][]string{
		{"review"},
		{"review", "merge"},
		{"review", "merge", "APP-1", "APP-2"},
		{"review", "merge", "APP-1", "--bogus"},
		{"review", "ready", "--kind", "plan"},
		{"review", "ready", "--plan", "p.md", "--kind", "code"},
		{"review", "ready"},
		{"review", "reply", "c_1"},
		{"review", "backfill", "--bogus"},
	} {
		var e *exitError
		if err := c.dispatch(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestParsePlan(t *testing.T) {
	p := parsePlan("APP-1", "/w", "## Goal\nA\n## Goal\nB\n## ???\nC\n")
	var ids []string
	for _, b := range p.Blocks {
		ids = append(ids, b.ID)
	}
	if p.Title != "" || strings.Join(ids, " ") != "goal goal-2 block" || p.Version != 1 || p.Key != "APP-1" || p.Root != "/w" {
		t.Fatalf("%+v", p)
	}
}

// mergeSetup starts the daemon, names the root with review ready, and adds a working plain terminal session in the group.
// It gives the root, the worktree and the frames. The caller runs the merge from the root.
func mergeSetup(t *testing.T, c *cli, x *binding.Index) (root, wt string, frames <-chan review.ReviewEvent) {
	t.Helper()
	book, frames := reviewDaemonWith(t, c, x)
	root, wt = gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	h1, working := "h1", session.PhaseWorking
	book.Apply(session.Patch{ID: "cli:h1", Source: session.FromHook, HarnessSession: &h1, Cwd: &wt, State: &working})
	c.wd = root
	return root, wt, frames
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

func TestReviewMerge(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "h1"
		}
		return ""
	}
	root, wt, frames := mergeSetup(t, c, nil)
	head := gitOut(t, wt, "rev-parse", "HEAD")
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--remove-group"}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"APP-1 is merged. Nothing is pushed.", "oversire item done APP-1", "The group is removed."} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if !strings.HasPrefix(s, "APP-1 is merged. Nothing is pushed.") {
		t.Error(s)
	}
	if got := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main"); got != head {
		t.Errorf("main is %s, want %s", got, head)
	}
	if isDir(filepath.Join(root, ".wt", "app-1")) {
		t.Error("the group stays")
	}
	awaitReview(t, frames, review.EventReviewMerged)
}

func TestReviewMergeRefusedForWorkingSession(t *testing.T) {
	c, _, _ := testCLI(t, "")
	root, wt, _ := mergeSetup(t, c, nil)
	old := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main")
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if err == nil || !strings.Contains(err.Error(), "The session of APP-1 works") {
		t.Fatal(err)
	}
	if e, ok := errors.AsType[*exitError](err); ok && e.code != 1 {
		t.Fatal(e.code)
	}
	if gitOut(t, filepath.Join(root, "app"), "rev-parse", "main") != old || !isDir(wt) {
		t.Fatal("main moved")
	}
}

func TestReviewMergeOrcaPaneOnly(t *testing.T) {
	c, _, _ := testCLI(t, "")
	book, _ := reviewDaemonWith(t, c, nil)
	root, wt := gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	working, rt, harness, terminal, key := session.PhaseWorking, agent.RuntimeOrca, "omp", "t1", "work:APP-1"
	book.Apply(session.Patch{ID: "p1", Source: session.FromOrca, Runtime: &rt, Harness: &harness, Terminal: &terminal, Key: &key, State: &working})
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "p1"})
	c.wd = root
	head := gitOut(t, wt, "rev-parse", "HEAD")
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main"); got != head {
		t.Fatalf("main is %s, want %s", got, head)
	}
}

func TestReviewMergeOrcaPaneNoSession(t *testing.T) {
	c, _, _ := testCLI(t, "")
	book, _ := reviewDaemonWith(t, c, nil)
	root, wt := gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	working, rt, key := session.PhaseWorking, agent.RuntimeOrca, "work:APP-1"
	book.Apply(session.Patch{ID: "other", Source: session.FromOrca, Runtime: &rt, Key: &key, State: &working})
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "nobody"})
	c.wd = root
	old := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main")
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if err == nil || !strings.Contains(err.Error(), "The session of APP-1 works. Wait for its hand-off. Do not stop it.") {
		t.Fatal(err)
	}
	if gitOut(t, filepath.Join(root, "app"), "rev-parse", "main") != old {
		t.Fatal("merged")
	}
}

// A Codex agent in an Orca pane merges its own review (CAR-10).
func TestReviewMergeCodexSession(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "cli:h1", "CODEX_THREAD_ID": "h1"})
	root, wt, _ := mergeSetup(t, c, nil)
	head := gitOut(t, wt, "rev-parse", "HEAD")
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main"); got != head {
		t.Errorf("main is %s, want %s", got, head)
	}
}

// An OpenCode agent in Orca merges its own review: the service pane of the caller has another harness session.
func TestReviewMergeOpenCodeSharedService(t *testing.T) {
	c, _, _ := testCLI(t, "")
	book, _ := reviewDaemonWith(t, c, nil)
	root, wt := gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	working, rt, harness, h1, h2, key := session.PhaseWorking, agent.RuntimeOrca, "opencode", "S1", "S2", "work:APP-1"
	book.Apply(session.Patch{ID: "P1", Source: session.FromOrca, Runtime: &rt, Harness: &harness, HarnessSession: &h1, Key: &key, State: &working})
	book.Apply(session.Patch{ID: "P2", Source: session.FromOrca, Runtime: &rt, Harness: &harness, HarnessSession: &h2})
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "P2", "OPENCODE_SESSION_ID": "S1"})
	c.wd = root
	head := gitOut(t, wt, "rev-parse", "HEAD")
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main"); got != head {
		t.Errorf("main is %s, want %s", got, head)
	}
}

// The service pane of OpenCode holds the harness session id of the caller too, so both entries are the caller.
func TestReviewMergeOpenCodeServicePaneHoldsCallerSession(t *testing.T) {
	c, _, _ := testCLI(t, "")
	book, _ := reviewDaemonWith(t, c, nil)
	root, wt := gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	working, rt, harness, h1, key := session.PhaseWorking, agent.RuntimeOrca, "opencode", "S1", "work:APP-1"
	book.Apply(session.Patch{ID: "P1", Source: session.FromOrca, Runtime: &rt, Harness: &harness, HarnessSession: &h1, Key: &key, State: &working})
	book.Apply(session.Patch{ID: "P2", Source: session.FromOrca, Runtime: &rt, Harness: &harness, HarnessSession: &h1})
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "P2", "OPENCODE_SESSION_ID": "S1"})
	c.wd = root
	head := gitOut(t, wt, "rev-parse", "HEAD")
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	if got := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main"); got != head {
		t.Errorf("main is %s, want %s", got, head)
	}
}

// Another OpenCode session works on the item, so the merge waits.
func TestReviewMergeOpenCodeAnotherSessionWorks(t *testing.T) {
	c, _, _ := testCLI(t, "")
	book, _ := reviewDaemonWith(t, c, nil)
	root, wt := gitGroup(t)
	c.wd = wt
	if err := c.dispatch(context.Background(), []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	working, rt, harness, h3, h1, key := session.PhaseWorking, agent.RuntimeOrca, "opencode", "S3", "S1", "work:APP-1"
	book.Apply(session.Patch{ID: "P1", Source: session.FromOrca, Runtime: &rt, Harness: &harness, HarnessSession: &h3, Key: &key, State: &working})
	book.Apply(session.Patch{ID: "P2", Source: session.FromOrca, Runtime: &rt, Harness: &harness, HarnessSession: &h1})
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "P2", "OPENCODE_SESSION_ID": "S1"})
	c.wd = root
	old := gitOut(t, filepath.Join(root, "app"), "rev-parse", "main")
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	if err == nil || !strings.Contains(err.Error(), "The session of APP-1 works. Wait for its hand-off. Do not stop it.") {
		t.Fatal(err)
	}
	if gitOut(t, filepath.Join(root, "app"), "rev-parse", "main") != old {
		t.Fatal("merged")
	}
}

// In OpenCode, the merge caller sends no pane key and sends its harness session id.
func TestMergeCallerOpenCodeNoPane(t *testing.T) {
	c, _, _ := testCLI(t, "")
	agentEnv(c, map[string]string{"ORCA_PANE_KEY": "P2", "OPENCODE_SESSION_ID": "S1"})
	got := c.mergeCaller("S1")
	want := &session.MergeCaller{HarnessSession: "S1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestReviewMergeConflict(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "h1"
		}
		return ""
	}
	root, _, _ := mergeSetup(t, c, nil)
	app := filepath.Join(root, "app")
	_ = os.WriteFile(filepath.Join(app, "n.go"), []byte("package app\n\nfunc Other() {}\n"), 0o644)
	gitOut(t, app, "add", "-A")
	gitOut(t, app, "commit", "-q", "-m", "Other")
	out.Reset()
	err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1"})
	e, ok := errors.AsType[*exitError](err)
	if !ok || e.code != 4 {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "APP-1 is not merged") || !strings.Contains(s, "n.go") {
		t.Fatal(s)
	}
}

func TestReviewMergeJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "h1"
		}
		return ""
	}
	mergeSetup(t, c, nil)
	out.Reset()
	if err := c.dispatch(context.Background(), []string{"review", "merge", "APP-1", "--json"}); err != nil {
		t.Fatal(err)
	}
	var res review.MergeResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || !res.Merged {
		t.Fatalf("%v %s", err, out)
	}
}

func TestReviewMergeSubItems(t *testing.T) {
	c, out, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "h1"
		}
		return ""
	}
	root, _ := gitGroup(t)
	dir := filepath.Join(root, "quick-fix")
	gitOut(t, filepath.Join(root, "app"), "worktree", "add", "-q", "-b", "quick-fix", dir, "main")
	_ = os.WriteFile(filepath.Join(dir, "q.go"), []byte("package app\n"), 0o644)
	gitOut(t, dir, "add", "-A")
	gitOut(t, dir, "commit", "-q", "-m", "Quick fix")
	x := binding.NewIndex("mbp", nil)
	rec, _ := json.Marshal(binding.WorktreeBinding{Key: "APP-7", Machine: "mbp", Root: root, Group: "quick-fix", Parent: "APP-1", Mode: binding.WorktreeOwn, Source: "link"})
	x.Apply([]fleet.StoreOp{{Collection: binding.CollectionWorktreeBindings, ID: "APP-7", Op: fleet.StorePut, Record: rec}})
	book, _ := reviewDaemonWith(t, c, x)
	ctx := context.Background()
	c.wd = dir
	if err := c.dispatch(ctx, []string{"review", "ready"}); err != nil {
		t.Fatal(err)
	}
	c.wd = filepath.Join(root, ".wt", "app-1", "app")
	if err := c.dispatch(ctx, []string{"review", "ready", "--key", "APP-1"}); err != nil {
		t.Fatal(err)
	}
	h1, working := "h1", session.PhaseWorking
	book.Apply(session.Patch{ID: "cli:h1", Source: session.FromHook, HarnessSession: &h1, Cwd: &root, State: &working})
	c.wd = root
	out.Reset()
	if err := c.dispatch(ctx, []string{"review", "merge", "APP-1", "--sub-items"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s := out.String(); !strings.Contains(s, "APP-7/app") || !strings.Contains(s, "APP-1/app") {
		t.Fatal(s)
	}
}

func TestReviewOldDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	c.getenv = func(k string) string {
		if k == "CLAUDE_CODE_SESSION_ID" {
			return "h1"
		}
		return ""
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		field := map[string]string{"merge": "caller", "submit": "writeTracker"}[path.Base(r.URL.Path)]
		if field == "" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":"The body is not valid JSON: json: unknown field \"%s\""}`, field)
	}))
	t.Cleanup(srv.Close)
	cfg := config.ServeConfig{Port: srv.Listener.Addr().(*net.TCPAddr).Port}
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &cfg}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"review", "merge", "APP-1"}, {"review", "submit", "APP-1", "--verdict", "approve"}} {
		if err := c.dispatch(context.Background(), args); err == nil || !strings.Contains(err.Error(), "Run oversire update") {
			t.Errorf("%v: %v", args, err)
		}
	}
}
