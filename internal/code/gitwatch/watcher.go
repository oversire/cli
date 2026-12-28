// Package gitwatch makes event rows from git with no git hooks (OVERSIRE-381): worktrees, commits, rebases, resets,
// merges and pushes. It reads the reflogs of the branches. kqueue tells when a ref folder changes.
package gitwatch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
)

const (
	debounce   = 2 * time.Second
	rescan     = time.Minute
	maxRead    = 1 << 20
	expectLife = 10 * time.Minute // how long an expected removal waits for its row
)

// The event kinds of the watcher.
const (
	KindWorktreeAdded   = "worktree.added"
	KindWorktreeRemoved = "worktree.removed"
	KindGitCommit       = "git.commit"
	KindGitRebase       = "git.rebase"
	KindGitReset        = "git.reset"
	KindGitMerge        = "git.merge"
	KindGitPush         = "git.push"
)

// Git runs git in a folder (proc.Git).
type Git interface {
	Run(ctx context.Context, dir string, args ...string) (string, error)
}

// Sessions gives the sessions of the book. A working session in a worktree makes its git rows agent rows.
type Sessions interface {
	All() []session.DaemonSession
}

// Adder takes the rows (session.Writer).
type Adder interface {
	AddSession(ctx context.Context, id string, d event.Draft)
}

// Items gives the item key of a place (event.Resolver).
type Items interface {
	Item(h event.Hint) string
}

type notifier interface {
	Changed() <-chan struct{}
	Watch(dirs []string)
	Run(ctx context.Context)
}

// stateKind is the documents in core.db: one for each repository. The id is its common git folder.
const stateKind = "code.gitwatch"

type repoState struct {
	Offsets   map[string]int64 `json:"offsets"` // reflog file → the bytes read
	Worktrees []worktree       `json:"worktrees"`
}

// MoveState copies <data>/gitwatch.json into core.db, one time.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	docs := db.Docs(stateKind)
	err := db.CopyOnce(ctx, data, "gitwatch.json", func(tx *store.Tx, body []byte) error {
		var old struct {
			Offsets map[string]int64      `json:"offsets"`
			Repos   map[string][]worktree `json:"repos"`
		}
		if err := json.Unmarshal(body, &old); err != nil {
			slog.WarnContext(ctx, "gitwatch: read the cursors", "err", err)
		}
		for gitdir, worktrees := range old.Repos {
			st := repoState{Offsets: map[string]int64{}, Worktrees: worktrees}
			logs := filepath.Join(gitdir, "logs") + string(filepath.Separator)
			for file, off := range old.Offsets {
				if strings.HasPrefix(file, logs) {
					st.Offsets[file] = off
				}
			}
			if err := docs.PutTx(tx, gitdir, st); err != nil {
				return err
			}
		}
		return nil
	})
	// A file that does not read is an empty state. It does not stop the start.
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		return nil
	}
	return err
}

type Watcher struct {
	git      Git
	sessions Sessions
	out      Adder
	items    Items
	roots    func(ctx context.Context) []string
	db       *store.DB
	log      *slog.Logger
	clock    func() time.Time
	notify   notifier

	onPush []func(ctx context.Context, p Push)

	scanning sync.Mutex // held for a whole scan, with its save. A read never waits for the save.

	mu    sync.Mutex
	repos map[string]*repoState // by common git folder
	dirty map[string]bool       // the repositories with a change that is not saved
	paths []string              // the checkouts of the last read of the roots
	last  []string              // the common git folders of the last scan

	expectMu sync.Mutex // apart from mu: a scan holds mu when it writes a row
	expects  map[string]expected
}

// expected is who removes a worktree folder soon.
type expected struct {
	actor event.ActorType
	name  string
	at    time.Time
}

// Push is a push that a reflog line shows. Dir is the worktree of the branch, else the common git folder.
type Push struct {
	Dir, Remote, Branch, Ref, SHA, Old, Worktree, Email string
	At                                                  time.Time
	Agent                                               bool // an agent session pushed
}

// OnPush adds a listener for each push. Call it before Run. A listener runs in the scan, so it must not wait.
func (w *Watcher) OnPush(f func(ctx context.Context, p Push)) {
	w.onPush = append(w.onPush, f)
}

// GitDirs gives the common git folders of the last scan.
func (w *Watcher) GitDirs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.last)
}

// Worktree is one linked worktree of a repository. Repo is the main checkout and Base its branch.
type Worktree struct {
	Path, Branch, Repo, Base string
}

// Worktrees gives the linked worktrees of the last scan, with no main checkout.
func (w *Watcher) Worktrees() []Worktree {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Worktree
	for _, gitdir := range w.last {
		main, base := filepath.Dir(gitdir), ""
		for _, wt := range w.repos[gitdir].Worktrees {
			if filepath.Base(gitdir) == ".git" && wt.Path == main {
				base = wt.Branch
			}
		}
		for _, wt := range w.repos[gitdir].Worktrees {
			if wt.Path != main {
				out = append(out, Worktree{Path: wt.Path, Branch: wt.Branch, Repo: main, Base: base})
			}
		}
	}
	return out
}

// NewWatcher reads the cursors of db. roots gives the checkouts and the folders that hold checkouts.
func NewWatcher(ctx context.Context, git Git, sessions Sessions, out Adder, items Items, roots func(context.Context) []string,
	db *store.DB, log *slog.Logger) *Watcher {
	if log == nil {
		log = slog.Default()
	}
	w := &Watcher{git: git, sessions: sessions, out: out, items: items, roots: roots, db: db, log: log, clock: time.Now,
		repos: map[string]*repoState{}, dirty: map[string]bool{}, expects: map[string]expected{}}
	docs, err := db.Docs(stateKind).All(ctx)
	if err != nil {
		log.WarnContext(ctx, "gitwatch: read the cursors", "err", err)
	}
	for _, d := range docs {
		st := &repoState{Offsets: map[string]int64{}}
		if err := json.Unmarshal(d.Body, st); err != nil {
			log.WarnContext(ctx, "gitwatch: read the cursors", "repo", d.ID, "err", err)
			continue
		}
		if st.Offsets == nil {
			st.Offsets = map[string]int64{}
		}
		w.repos[d.ID] = st
	}
	return w
}

// Expect gives the next worktree.removed row of the folder dir this actor: the watcher sees only that the folder is
// gone. It holds 10 minutes. Call it before the removal, and call cancel when the folder stays.
func (w *Watcher) Expect(dir string, actor event.ActorType, name string) (cancel func()) {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real // git keeps the real path
	}
	w.expectMu.Lock()
	defer w.expectMu.Unlock()
	w.expects[dir] = expected{actor, name, w.clock()}
	return func() {
		w.expectMu.Lock()
		defer w.expectMu.Unlock()
		delete(w.expects, dir)
	}
}

// remover takes the expected actor of a removed folder.
func (w *Watcher) remover(dir string) (expected, bool) {
	w.expectMu.Lock()
	defer w.expectMu.Unlock()
	x, ok := w.expects[dir]
	delete(w.expects, dir)
	return x, ok && w.clock().Sub(x.at) < expectLife
}

// Run reads at the start, 2 s after a ref folder changes, and each minute.
func (w *Watcher) Run(ctx context.Context) error {
	n, err := newNotifier()
	if err != nil {
		w.log.WarnContext(ctx, "gitwatch: no file events; a read each 2 s", "err", err)
		n = &pollNotifier{ch: make(chan struct{}, 1)}
	}
	w.notify = n
	go n.Run(ctx)
	w.Refresh(ctx)
	w.Scan(ctx)
	tick := time.NewTicker(rescan)
	defer tick.Stop()
	var later <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-n.Changed():
			if later == nil {
				later = time.After(debounce)
			}
		case <-later:
			later = nil
			w.Scan(ctx)
		case <-tick.C:
			w.Refresh(ctx)
			w.Scan(ctx)
		}
	}
}

// Refresh reads the roots again. A root can call a runtime CLI, so this runs only each minute.
func (w *Watcher) Refresh(ctx context.Context) {
	paths := w.checkouts(ctx)
	w.mu.Lock()
	w.paths = paths
	w.mu.Unlock()
}

// Scan reads the new reflog lines and the worktree changes of each repository and writes their rows.
// The first read of a repository only sets the cursors.
func (w *Watcher) Scan(ctx context.Context) int {
	w.scanning.Lock()
	defer w.scanning.Unlock()
	rows := w.scan(ctx)
	w.save(ctx)
	return rows
}

func (w *Watcher) scan(ctx context.Context) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	rows := 0
	var dirs []string
	seen := map[string]bool{}
	if w.paths == nil {
		w.paths = w.checkouts(ctx)
	}
	for _, path := range w.paths {
		r, ok := openRepo(path)
		if !ok || seen[r.gitdir] {
			continue
		}
		seen[r.gitdir] = true
		dirs = append(dirs, r.dirs()...)
		st, known := w.repos[r.gitdir]
		if known {
			rows += w.worktreeRows(ctx, st.Worktrees, r.worktrees)
		} else {
			st = &repoState{Offsets: map[string]int64{}}
			w.repos[r.gitdir] = st
		}
		if !known || !sameWorktrees(st.Worktrees, r.worktrees) {
			st.Worktrees = append([]worktree(nil), r.worktrees...)
			w.dirty[r.gitdir] = true
		}
		for ref, file := range r.logs() {
			n, moved := w.readLog(ctx, r, st.Offsets, ref, file, known)
			rows += n
			if moved {
				w.dirty[r.gitdir] = true
			}
		}
	}
	w.last = w.last[:0]
	for gitdir := range seen {
		w.last = append(w.last, gitdir)
	}
	slices.Sort(w.last)
	for gitdir, st := range w.repos {
		for file := range st.Offsets {
			if _, err := os.Stat(file); err != nil {
				delete(st.Offsets, file)
				w.dirty[gitdir] = true
			}
		}
	}
	if w.notify != nil {
		w.notify.Watch(dirs)
	}
	return rows
}

// checkouts expands the roots: a root with .git is a checkout, else each child folder with .git is one.
func (w *Watcher) checkouts(ctx context.Context) []string {
	var out []string
	for _, root := range w.roots(ctx) {
		if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
			out = append(out, root)
			continue
		}
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			p := filepath.Join(root, e.Name())
			if e.IsDir() {
				if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
					out = append(out, p)
				}
			}
		}
	}
	return out
}

// readLog writes a row for each new line of one reflog. A new file of a known repository is read from the start.
func (w *Watcher) readLog(ctx context.Context, r repo, offsets map[string]int64, ref, file string, known bool) (int, bool) {
	fi, err := os.Stat(file)
	if err != nil {
		return 0, false
	}
	off, has := offsets[file]
	if !has && !known {
		offsets[file] = fi.Size()
		return 0, true
	}
	if fi.Size() < off {
		off = 0 // git rewrote the reflog; the ids drop the rows that came before
	}
	if fi.Size() == off {
		if !has {
			offsets[file] = off
			return 0, true
		}
		return 0, false
	}
	f, err := os.Open(file)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(io.NewSectionReader(f, off, fi.Size()-off), maxRead))
	if err != nil {
		return 0, false
	}
	end := bytes.LastIndexByte(b, '\n')
	if end < 0 {
		return 0, false
	}
	rows := 0
	for line := range bytes.SplitSeq(b[:end], []byte("\n")) {
		if e, ok := parseEntry(line); ok && w.row(ctx, r, ref, e) {
			rows++
		}
	}
	offsets[file] = off + int64(end) + 1
	return rows, true
}

// row maps one reflog line to a row. Lines of other kinds (branch, checkout, other fetches) give none.
func (w *Watcher) row(ctx context.Context, r repo, ref string, e entry) bool {
	c, ok := e.change(ref)
	if !ok {
		return false
	}
	wt := r.worktreeOf(c.branch)
	dir := cmp.Or(wt, r.gitdir)
	body := w.describe(ctx, dir, wt, e, &c)
	d := event.Draft{ID: "git:" + e.new + ":" + ref, At: e.at, Kind: c.kind, ActorType: event.ActorHuman, Actor: e.email, Via: "git", Summary: c.summary}
	if d.At.IsZero() {
		d.At = w.clock()
	}
	var sess session.DaemonSession
	if s, ok := w.agent(wt, d.At); ok {
		sess = s
		d.ActorType, d.Actor, d.Via = event.ActorAgent, "", "git"
	}
	d.Payload, _ = json.Marshal(c.payload)
	d.Item = w.item(c, sess.Key, wt, body)
	w.out.AddSession(ctx, sess.ID, d)
	if c.kind == KindGitPush {
		p := Push{Dir: dir, Remote: c.remote, Branch: c.branch, Ref: ref, SHA: e.new, Old: e.old, Worktree: wt, Email: e.email, At: d.At, Agent: sess.ID != ""}
		for _, f := range w.onPush {
			f(ctx, p)
		}
	}
	return true
}

// describe adds what git knows of the new commit to c: the subject, the worktree and the counts. It gives the message.
func (w *Watcher) describe(ctx context.Context, dir, wt string, e entry, c *change) string {
	body, _ := w.git.Run(ctx, dir, "log", "-1", "--format=%B", e.new)
	subject, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	if subject != "" {
		c.payload["subject"] = subject
	}
	if c.summary == "" {
		c.summary = cmp.Or(subject, "Commit on "+c.branch)
	}
	if wt != "" {
		c.payload["worktree"] = wt
	}
	w.numstat(ctx, dir, e, c.payload)
	if c.kind == KindGitMerge && !zero(e.old) {
		c.payload["from"] = e.old
	}
	if (c.kind == KindGitMerge || c.kind == KindGitPush) && !zero(e.old) {
		if n, err := w.git.Run(ctx, dir, "rev-list", "--count", e.old+".."+e.new); err == nil {
			if count, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
				c.payload["commits"] = count
			}
		}
	}
	return body
}

// item gives the item key of the row of c, or "".
func (w *Watcher) item(c change, sessionKey, wt, body string) string {
	if w.items == nil {
		return ""
	}
	h := event.Hint{SessionKey: sessionKey, Path: wt, Branch: c.branch, Message: body}
	if from, _ := c.payload["branch"].(string); c.kind == KindGitMerge && from != "" && from != "pull" {
		h.Branch = from // the merged branch names the item, not the base
	}
	return w.items.Item(h)
}

// numstat adds files, add and del: the change from old to new, or of the commit alone for a new ref.
func (w *Watcher) numstat(ctx context.Context, dir string, e entry, p map[string]any) {
	args := []string{"diff", "--numstat", e.old, e.new}
	if zero(e.old) {
		args = []string{"show", "--numstat", "--format=", e.new}
	}
	out, err := w.git.Run(ctx, dir, args...)
	if err != nil {
		return
	}
	files, add, del := 0, 0, 0
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		files++
		a, _ := strconv.Atoi(f[0]) // "-" for a binary file
		r, _ := strconv.Atoi(f[1])
		add, del = add+a, del+r
	}
	p["files"], p["add"], p["del"] = files, add, del
}

// agent gives the session in the worktree that was in a turn at the time at: it works now, or its state changed after at.
// The scan runs after the debounce, so an agent that commits and then ends its turn still owns the commit.
// A reflog time has whole seconds.
func (w *Watcher) agent(wt string, at time.Time) (session.DaemonSession, bool) {
	if wt == "" || w.sessions == nil {
		return session.DaemonSession{}, false
	}
	for _, s := range w.sessions.All() {
		if s.Cwd != wt && !strings.HasPrefix(s.Cwd, wt+string(filepath.Separator)) {
			continue
		}
		if s.State == session.PhaseWorking || !s.StateSince.Before(at) {
			return s, true
		}
	}
	return session.DaemonSession{}, false
}

func (w *Watcher) worktreeRows(ctx context.Context, old, now []worktree) int {
	rows := 0
	had := map[string]worktree{}
	for _, t := range old {
		had[t.Path] = t
	}
	has := map[string]bool{}
	for _, t := range now {
		has[t.Path] = true
		if _, ok := had[t.Path]; ok {
			continue
		}
		at := t.at
		if at.IsZero() {
			at = w.clock()
		}
		w.worktreeRow(ctx, t, KindWorktreeAdded, at, "Added worktree "+filepath.Base(t.Path))
		rows++
	}
	for _, t := range old {
		if !has[t.Path] {
			w.worktreeRow(ctx, t, KindWorktreeRemoved, w.clock(), "Removed worktree "+filepath.Base(t.Path))
			rows++
		}
	}
	return rows
}

func (w *Watcher) worktreeRow(ctx context.Context, t worktree, kind string, at time.Time, summary string) {
	verb := strings.TrimPrefix(kind, "worktree.")
	d := event.Draft{ID: "worktree:" + t.Path + ":" + verb + ":" + strconv.FormatInt(at.UnixMilli(), 10), At: at, Kind: kind,
		ActorType: event.ActorHuman, Via: "git", Summary: summary}
	if kind == KindWorktreeRemoved {
		if x, ok := w.remover(t.Path); ok {
			d.ActorType, d.Actor = x.actor, x.name
		}
	}
	p := map[string]any{"worktree": t.Path}
	if t.Branch != "" {
		p["branch"] = t.Branch
		summary += " on " + t.Branch
	}
	d.Summary = summary
	d.Payload, _ = json.Marshal(p)
	if w.items != nil {
		d.Item = w.items.Item(event.Hint{Path: t.Path, Branch: t.Branch})
	}
	w.out.AddSession(ctx, "", d)
}

// save writes the changed repositories, also when the caller stops: their rows are out. A failed write stays for the
// next scan. Only a scan changes the repositories, so the caller holds scanning and not mu.
func (w *Watcher) save(ctx context.Context) {
	if len(w.dirty) == 0 {
		return
	}
	docs := w.db.Docs(stateKind)
	err := w.db.Tx(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		for gitdir := range w.dirty {
			if err := docs.PutTx(tx, gitdir, w.repos[gitdir]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		w.log.WarnContext(ctx, "gitwatch: save the cursors", "err", err)
		return
	}
	clear(w.dirty)
}

func sameWorktrees(a, b []worktree) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].Branch != b[i].Branch {
			return false
		}
	}
	return true
}
