package gitwatch

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
)

type rows struct {
	mu  sync.Mutex
	got []event.Draft
	ses []string
}

func (r *rows) AddSession(_ context.Context, id string, d event.Draft) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got, r.ses = append(r.got, d), append(r.ses, id)
}

func (r *rows) take() []event.Draft {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.got
	r.got, r.ses = nil, nil
	return out
}

type book []session.DaemonSession

func (b book) All() []session.DaemonSession { return b }

func script(t *testing.T, root, step string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fixture script needs sh")
	}
	if out, err := exec.Command("sh", "testdata/make-repo.sh", root, step).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", step, err, out)
	}
}

// places gives the item of a row by the rules that these tests need: the key app-N in the worktree path, the
// branch or the message.
type places struct{}

var appKey = regexp.MustCompile(`(?i)\bapp-\d+\b`)

func (places) Item(h event.Hint) string {
	for _, text := range []string{filepath.ToSlash(h.Path), h.Branch, h.Message} {
		if key := appKey.FindString(text); key != "" {
			return strings.ToUpper(key)
		}
	}
	return ""
}

func payload(t *testing.T, d event.Draft) (p map[string]any) {
	t.Helper()
	if err := json.Unmarshal(d.Payload, &p); err != nil {
		t.Fatalf("%s: payload %s", d.ID, d.Payload)
	}
	return p
}

// checked compares a row with its entry in event-kinds.json.
func checked(t *testing.T, d event.Draft) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "schema", "event-kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Kinds []struct {
			Kind       string            `json:"kind"`
			ActorTypes []event.ActorType `json:"actorTypes"`
			Private    bool              `json:"private"`
			Payload    struct {
				Properties map[string]json.RawMessage `json:"properties"`
				Required   []string                   `json:"required"`
			} `json:"payload"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(data, &cat); err != nil {
		t.Fatal(err)
	}
	got := payload(t, d)
	for _, k := range cat.Kinds {
		if k.Kind != d.Kind {
			continue
		}
		if !slices.Contains(k.ActorTypes, d.ActorType) || k.Private != d.Private || utf8.RuneCountInString(d.Summary) > event.MaxSummary {
			t.Errorf("%s: actor type %s, private %v, summary %q", d.ID, d.ActorType, d.Private, d.Summary)
		}
		for name := range got {
			if _, ok := k.Payload.Properties[name]; !ok {
				t.Errorf("%s: payload field %s", d.ID, name)
			}
		}
		for _, name := range k.Payload.Required {
			if _, ok := got[name]; !ok {
				t.Errorf("%s: payload needs %s", d.ID, name)
			}
		}
		return
	}
	t.Errorf("%s: %s is not in the catalog", d.ID, d.Kind)
}

func newDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func watcher(t *testing.T, root string, sessions Sessions, out Adder, db *store.DB) *Watcher {
	t.Helper()
	return NewWatcher(t.Context(), proc.NewGit(proc.Local{}), sessions, out, places{},
		func(context.Context) []string { return []string{root} }, db, nil)
}

func setup(t *testing.T, sessions Sessions) (string, *rows, func() *Watcher) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script(t, root, "base")
	out := &rows{}
	db := newDB(t)
	return root, out, func() *Watcher { return watcher(t, root, sessions, out, db) }
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-C", dir}, args...)...)
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Dev", "GIT_AUTHOR_EMAIL=dev@example.com", "GIT_COMMITTER_NAME=Dev", "GIT_COMMITTER_EMAIL=dev@example.com")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func byKind(got []event.Draft) map[string][]event.Draft {
	m := map[string][]event.Draft{}
	for _, d := range got {
		m[d.Kind] = append(m[d.Kind], d)
	}
	return m
}

func TestReflogRows(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	w := mk()
	if n := w.Scan(ctx); n != 0 {
		t.Fatalf("the first read gives %d rows", n)
	}
	script(t, root, "work")
	w.Scan(ctx)
	got := out.take()
	var kinds []string
	for _, d := range got {
		kinds = append(kinds, d.Kind)
	}
	sort.Strings(kinds)
	want := []string{"git.commit", "git.commit", "git.commit", "git.merge", "git.push", "git.rebase", "git.reset", "worktree.added"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("kinds %v, want %v", kinds, want)
	}
	ids := map[string]bool{}
	for _, d := range got {
		checked(t, d)
		if ids[d.ID] {
			t.Errorf("same id %s", d.ID)
		}
		ids[d.ID] = true
	}
	k := byKind(got)
	wt := filepath.Join(root, ".wt", "app-7", "app")
	var add event.Draft
	for _, d := range k["git.commit"] {
		if d.Summary == "Add b" {
			add = d
		}
	}
	p := payload(t, add)
	if add.Item != "APP-7" || add.ActorType != event.ActorHuman || add.Actor != "dev@example.com" || p["worktree"] != wt ||
		p["files"] != 1.0 || p["add"] != 2.0 || p["del"] != 0.0 {
		t.Errorf("commit %+v %s", add, add.Payload)
	}
	m := k["git.merge"][0]
	p = payload(t, m)
	if m.Summary != "Merged app-7 into main" || m.Item != "APP-7" || p["mode"] != "fastForward" || p["commits"] != 2.0 || p["from"] == nil || m.ID != "git:"+p["sha"].(string)+":refs/heads/main" {
		t.Errorf("merge %+v %s", m, m.Payload)
	}
	if push := k["git.push"][0]; push.ID != "git:"+p["sha"].(string)+":refs/remotes/origin/main" || push.Summary != "Pushed main to origin" {
		t.Errorf("push %+v", push)
	}
	if r := k["git.rebase"][0]; r.Item != "APP-7" {
		t.Errorf("rebase %+v", r)
	}
	if r := k["git.reset"][0]; r.Summary != "Reset app-7 to HEAD~1" {
		t.Errorf("reset %+v", r)
	}
	if a := k["worktree.added"][0]; a.Item != "APP-7" || a.Summary != "Added worktree app on app-7" {
		t.Errorf("worktree %+v", a)
	}

	// A second read, and a new watcher on the same cursors, give no rows.
	if n := w.Scan(ctx); n != 0 {
		t.Fatalf("second read: %d rows", n)
	}
	if n := mk().Scan(ctx); n != 0 {
		t.Fatalf("restart: %d rows", n)
	}

	if out, err := exec.Command("git", "-C", filepath.Join(root, "app"), "worktree", "remove", "--force", wt).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w.Scan(ctx)
	if got := out.take(); len(got) != 1 || got[0].Kind != KindWorktreeRemoved || got[0].Item != "APP-7" {
		t.Fatalf("%+v", got)
	}
}

// A cursor that is lost reads the reflog from its start. Each row that came before has the same id, so the event log
// keeps one.
func TestLostOffsetKeepsTheRowIDs(t *testing.T) {
	t.Parallel()
	root, _, _ := setup(t, nil)
	out, db, ctx := &rows{}, newDB(t), context.Background()
	w := watcher(t, root, nil, out, db)
	w.Scan(ctx)
	script(t, root, "work")
	w.Scan(ctx)
	first := out.take()
	docs := db.Docs(stateKind)
	list, err := docs.All(ctx)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	var st repoState
	if err := json.Unmarshal(list[0].Body, &st); err != nil {
		t.Fatal(err)
	}
	clear(st.Offsets)
	if err := docs.Put(ctx, list[0].ID, st); err != nil {
		t.Fatal(err)
	}
	watcher(t, root, nil, out, db).Scan(ctx)
	again := map[string]bool{}
	for _, d := range out.take() {
		again[d.ID] = true
	}
	for _, d := range first {
		if strings.HasPrefix(d.Kind, "git.") && !again[d.ID] {
			t.Errorf("%s came again with another id", d.ID)
		}
	}
}

// oldFile gives gitwatch.json as the old daemon wrote it after it read each reflog of the repository to its end.
func oldFile(t *testing.T, gitdir string) []byte {
	t.Helper()
	r, ok := openRepo(filepath.Dir(gitdir))
	if !ok {
		t.Fatal("no repository")
	}
	offsets := map[string]int64{}
	for _, file := range r.logs() {
		fi, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		offsets[file] = fi.Size()
	}
	body, err := json.Marshal(map[string]any{"offsets": offsets, "repos": map[string]any{gitdir: r.worktrees}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestMoveState(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file func(t *testing.T, gitdir string) []byte // nil: no old file
		rows int                                      // the rows of the one commit after the old daemon stopped
	}{
		{"the old file", oldFile, 1},
		{"no old file", nil, 0},
		{"a damaged file", func(*testing.T, string) []byte { return []byte("{") }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, out, _ := setup(t, nil)
			app, data, db, ctx := filepath.Join(root, "app"), t.TempDir(), newDB(t), context.Background()
			old := filepath.Join(data, "gitwatch.json")
			write := func(body []byte) {
				if err := os.WriteFile(old, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			start := func() []event.Draft {
				if err := MoveState(ctx, data, db); err != nil {
					t.Fatal(err)
				}
				watcher(t, root, nil, out, db).Scan(ctx)
				return out.take()
			}
			script(t, root, "work")
			if tc.file != nil {
				write(tc.file(t, filepath.Join(app, ".git")))
			}
			git(t, app, "commit", "--allow-empty", "-qm", "While the daemon was off")
			got := start()
			if len(got) != tc.rows || (tc.rows == 1 && got[0].Summary != "While the daemon was off") {
				t.Fatalf("%+v", got)
			}
			// A second start copies nothing: a change of the old file has no effect.
			if tc.file == nil {
				return
			}
			write([]byte(`{"offsets":{},"repos":{"` + filepath.ToSlash(filepath.Join(app, ".git")) + `":[]}}`))
			if got := start(); len(got) != 0 {
				t.Fatalf("second start: %+v", got)
			}
		})
	}
}

func TestAgentCommit(t *testing.T) {
	t.Parallel()
	var sessions book
	root, out, mk := setup(t, &sessions)
	ctx := context.Background()
	w := mk()
	w.Scan(ctx)
	wt := filepath.Join(root, ".wt", "app-7", "app")
	sessions = book{{ID: "s1", Key: "work:APP-7", Harness: "claude", State: session.PhaseWorking, Cwd: wt}}
	script(t, root, "work")
	w.Scan(ctx)
	out.mu.Lock()
	defer out.mu.Unlock()
	agent := 0
	for i, d := range out.got {
		if d.Kind == KindGitCommit && d.Summary == "Add b" && (d.ActorType != event.ActorAgent || out.ses[i] != "s1" || d.Actor != "") {
			t.Errorf("%+v %q", d, out.ses[i])
		}
		if d.ActorType == event.ActorAgent {
			agent++
		}
	}
	// The worktree rows: commits, rebase and reset. The main rows stay human.
	if agent != 4 {
		t.Errorf("agent rows %d", agent)
	}
}

// A turn that ends before the scan still owns its commit. A commit after the turn is human.
func TestCommitBeforeTheTurnEnded(t *testing.T) {
	t.Parallel()
	var sessions book
	root, out, mk := setup(t, &sessions)
	ctx := context.Background()
	w := mk()
	w.Scan(ctx)
	wt := filepath.Join(root, ".wt", "app-7", "app")
	git(t, filepath.Join(root, "app"), "worktree", "add", "-q", wt, "-b", "app-7")
	w.Scan(ctx)
	git(t, wt, "commit", "--allow-empty", "-qm", "In the turn")
	sessions = book{{ID: "s1", Harness: "claude", State: session.PhaseWaiting, StateSince: time.Now().Add(time.Second), Cwd: wt}}
	w.Scan(ctx)
	sessions[0].StateSince = time.Now().Add(-time.Hour)
	git(t, wt, "commit", "--allow-empty", "-qm", "After the turn")
	w.Scan(ctx)
	out.mu.Lock()
	defer out.mu.Unlock()
	got := map[string]event.ActorType{}
	for _, d := range out.got {
		if d.Kind == KindGitCommit {
			got[d.Summary] = d.ActorType
		}
	}
	if got["In the turn"] != event.ActorAgent || got["After the turn"] != event.ActorHuman {
		t.Errorf("%v", got)
	}
}

func TestWatcherWorktrees(t *testing.T) {
	t.Parallel()
	root, _, mk := setup(t, nil)
	ctx := context.Background()
	git(t, filepath.Join(root, "app"), "worktree", "add", "-q", "-b", "quick", filepath.Join(root, "quick"))
	w := mk()
	w.Scan(ctx)
	got := w.Worktrees()
	if len(got) != 1 || got[0] != (Worktree{Path: filepath.Join(root, "quick"), Branch: "quick", Repo: filepath.Join(root, "app"), Base: "main"}) {
		t.Fatalf("%+v", got)
	}
}

// TestWorktreesDuringAWrite reads the worktrees while the scan waits for the writer of core.db.
func TestWorktreesDuringAWrite(t *testing.T) {
	t.Parallel()
	root, _, mk := setup(t, nil)
	git(t, filepath.Join(root, "app"), "worktree", "add", "-q", "-b", "quick", filepath.Join(root, "quick"))
	w := mk()
	scanned, read := make(chan struct{}), make(chan struct{})
	err := w.db.Tx(t.Context(), func(*store.Tx) error {
		go func() {
			defer close(scanned)
			w.Scan(context.Background())
		}()
		go func() {
			defer close(read)
			for len(w.Worktrees()) == 0 {
				time.Sleep(time.Millisecond)
			}
		}()
		select {
		case <-read:
		case <-time.After(30 * time.Second):
			t.Error("the read waits for the write")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-scanned
}

// TestExpectedRemoval gives the row of a removal the actor that was told before it.
func TestExpectedRemoval(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	app, w := filepath.Join(root, "app"), mk()
	for _, tc := range []struct {
		name   string
		expect bool
		fails  bool // the folder stays at the first try, and a person removes it by hand
		actor  event.ActorType
		who    string
	}{
		{name: "expected", expect: true, actor: event.ActorSystem, who: "cleanup"},
		{name: "not expected", actor: event.ActorHuman},
		{name: "cancelled", expect: true, fails: true, actor: event.ActorHuman},
	} {
		dir := filepath.Join(root, "quick")
		git(t, app, "worktree", "add", "-q", "-B", "quick", dir)
		w.Refresh(ctx)
		w.Scan(ctx)
		out.take()
		if tc.expect {
			cancel := w.Expect(dir, event.ActorSystem, "cleanup")
			if tc.fails {
				cancel()
			}
		}
		git(t, app, "worktree", "remove", dir)
		w.Scan(ctx)
		got := byKind(out.take())[KindWorktreeRemoved]
		if len(got) != 1 || got[0].ActorType != tc.actor || got[0].Actor != tc.who {
			t.Fatalf("%s: %+v", tc.name, got)
		}
	}
}

func TestFetchFastForwardIsAMerge(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	app := filepath.Join(root, "app")
	clone := filepath.Join(t.TempDir(), "clone") // outside the root: the watcher does not scan it
	git(t, app, "clone", "-q", "-b", "main", filepath.Join(root, "remote.git"), clone)
	git(t, clone, "commit", "--allow-empty", "-qm", "Other item", "-m", "Item: APP-9")
	git(t, clone, "push", "-q", "origin", "main")
	git(t, app, "checkout", "-q", "-b", "dev")
	w := mk()
	w.Scan(ctx)
	out.take()

	// A plain fetch moves origin/main only: no row.
	git(t, app, "fetch", "-q", "origin")
	w.Scan(ctx)
	if got := out.take(); len(got) != 0 {
		t.Fatalf("a plain fetch gave %+v", got)
	}

	// The command of the base sync of review merge. Git writes it into the reflog of main.
	git(t, clone, "commit", "--allow-empty", "-qm", "Next")
	git(t, clone, "push", "-q", "origin", "main")
	git(t, app, "fetch", "--quiet", "origin", "main:main")
	log, err := os.ReadFile(filepath.Join(app, ".git", "logs", "refs", "heads", "main"))
	if err != nil || !strings.Contains(string(log), "\tfetch --quiet origin main:main: fast-forward\n") {
		t.Fatalf("%v: the reflog of main is\n%s", err, log)
	}
	w.Scan(ctx)
	got := out.take()
	if len(got) != 1 || got[0].Kind != KindGitMerge {
		t.Fatalf("%+v", got)
	}
	p := payload(t, got[0])
	if got[0].Summary != "Merged origin/main into main" || p["mode"] != "fastForward" || p["branch"] != "origin/main" || p["ref"] != "refs/heads/main" || p["commits"] != 2.0 {
		t.Fatalf("%+v %s", got[0], got[0].Payload)
	}
	checked(t, got[0])
}

func TestFetchFF(t *testing.T) {
	for msg, want := range map[string]string{
		"fetch --quiet origin main:main: fast-forward":                        "origin/main",
		"fetch origin main:main: fast-forward":                                "origin/main",
		"fetch -q --no-tags up +refs/heads/dev:refs/heads/main: fast-forward": "up/dev",
		"fetch origin main:other: fast-forward":                               "",
		"fetch origin main: fast-forward":                                     "",
		"fetch origin main:main: forced-update":                               "",
		"merge origin/main: Fast-forward":                                     "",
	} {
		if got := fetchFF(msg, "main"); got != want {
			t.Errorf("%q: got %q, want %q", msg, got, want)
		}
	}
}

func pushes(w *Watcher) func() []Push {
	var mu sync.Mutex
	var got []Push
	w.OnPush(func(_ context.Context, p Push) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
	})
	return func() []Push {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func TestOnPushCallsListeners(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	app := filepath.Join(root, "app")
	w := mk()
	got := pushes(w)
	w.Scan(ctx)
	git(t, app, "commit", "--allow-empty", "-qm", "Next")
	git(t, app, "push", "-q", "origin", "main")
	w.Scan(ctx)
	sha := strings.TrimSpace(gitOut(t, app, "rev-parse", "HEAD"))
	p := got()
	if len(p) != 1 || p[0].SHA != sha || p[0].Remote != "origin" || p[0].Branch != "main" || p[0].Ref != "refs/remotes/origin/main" ||
		p[0].Dir != app || p[0].Email != "dev@example.com" || p[0].Agent {
		t.Fatalf("%+v", p)
	}
	k := byKind(out.take())
	if len(k["git.push"]) != 1 || k["git.push"][0].ID != "git:"+sha+":refs/remotes/origin/main" {
		t.Fatalf("%+v", k["git.push"])
	}
	if dirs := w.GitDirs(); len(dirs) != 1 || dirs[0] != filepath.Join(app, ".git") {
		t.Fatalf("git dirs %v", dirs)
	}
}

func TestOnPushNotForCommit(t *testing.T) {
	t.Parallel()
	root, out, mk := setup(t, nil)
	ctx := context.Background()
	w := mk()
	got := pushes(w)
	w.Scan(ctx)
	git(t, filepath.Join(root, "app"), "commit", "--allow-empty", "-qm", "Next")
	w.Scan(ctx)
	if p := got(); len(p) != 0 {
		t.Fatalf("%+v", p)
	}
	if k := byKind(out.take()); len(k["git.commit"]) != 1 {
		t.Fatalf("%+v", k)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	b, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
