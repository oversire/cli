// Package gitwatch makes event rows from git with no git hooks (OVERSIRE-381): worktrees, commits, rebases, resets,
// merges and pushes. It reads the reflogs of the branches. kqueue tells when a ref folder changes.
package gitwatch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
)

const (
	debounce   = 2 * time.Second
	rescan     = time.Minute
	maxRead    = 1 << 20
	expectLife = 10 * time.Minute // how long an expected removal waits for its row
)

// Git runs git in a folder (proc.Git).
type Git interface {
	Run(ctx context.Context, dir string, args ...string) (string, error)
}

// Sessions gives the sessions of the book. A working session in a worktree makes its git rows agent rows.
type Sessions interface {
	All() []wire.DaemonSession
}

// Adder takes the rows (capture.Writer).
type Adder interface {
	AddSession(ctx context.Context, session string, d wire.EventDraft)
}

// Items gives the item key of a place (events.Resolver).
type Items interface {
	Item(h events.Hint) string
}

type notifier interface {
	Changed() <-chan struct{}
	Watch(dirs []string)
	Run(ctx context.Context)
}

// state is kept in <data>/gitwatch.json.
type state struct {
	Offsets map[string]int64      `json:"offsets"` // reflog file → the bytes read
	Repos   map[string][]worktree `json:"repos"`   // common git folder → its worktrees
}

type Watcher struct {
	git      Git
	sessions Sessions
	out      Adder
	items    Items
	roots    func(ctx context.Context) []string
	path     string
	log      *slog.Logger
	clock    func() time.Time
	notify   notifier

	onPush []func(ctx context.Context, p Push)

	mu    sync.Mutex
	state state
	paths []string // the checkouts of the last read of the roots
	last  []string // the common git folders of the last scan

	expectMu sync.Mutex // apart from mu: a scan holds mu when it writes a row
	expects  map[string]expected
}

// expected is who removes a worktree folder soon.
type expected struct {
	actor wire.ActorType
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
		for _, wt := range w.state.Repos[gitdir] {
			if filepath.Base(gitdir) == ".git" && wt.Path == main {
				base = wt.Branch
			}
		}
		for _, wt := range w.state.Repos[gitdir] {
			if wt.Path != main {
				out = append(out, Worktree{Path: wt.Path, Branch: wt.Branch, Repo: main, Base: base})
			}
		}
	}
	return out
}

// NewWatcher reads the cursors in path. roots gives the checkouts and the folders that hold checkouts.
func NewWatcher(git Git, sessions Sessions, out Adder, items Items, roots func(context.Context) []string, path string, log *slog.Logger) *Watcher {
	if log == nil {
		log = slog.Default()
	}
	w := &Watcher{git: git, sessions: sessions, out: out, items: items, roots: roots, path: path, log: log, clock: time.Now,
		state: state{Offsets: map[string]int64{}, Repos: map[string][]worktree{}}, expects: map[string]expected{}}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &w.state); err != nil {
			log.Warn("gitwatch: read the cursors", "err", err)
		}
	}
	if w.state.Offsets == nil {
		w.state.Offsets = map[string]int64{}
	}
	if w.state.Repos == nil {
		w.state.Repos = map[string][]worktree{}
	}
	return w
}

// Expect gives the next worktree.removed row of the folder dir this actor: the watcher sees only that the folder is
// gone. It holds 10 minutes. Call it before the removal, and call cancel when the folder stays.
func (w *Watcher) Expect(dir string, actor wire.ActorType, name string) (cancel func()) {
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
		w.log.Warn("gitwatch: no file events; a read each 2 s", "err", err)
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
	w.mu.Lock()
	defer w.mu.Unlock()
	rows, changed := 0, false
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
		old, known := w.state.Repos[r.gitdir]
		if known {
			rows += w.worktreeRows(ctx, old, r.worktrees)
		}
		if !known || !sameWorktrees(old, r.worktrees) {
			w.state.Repos[r.gitdir] = append([]worktree(nil), r.worktrees...)
			changed = true
		}
		for ref, file := range r.logs() {
			n, moved := w.readLog(ctx, r, ref, file, known)
			rows += n
			changed = changed || moved
		}
	}
	w.last = w.last[:0]
	for gitdir := range seen {
		w.last = append(w.last, gitdir)
	}
	slices.Sort(w.last)
	for file := range w.state.Offsets {
		if _, err := os.Stat(file); err != nil {
			delete(w.state.Offsets, file)
			changed = true
		}
	}
	if w.notify != nil {
		w.notify.Watch(dirs)
	}
	if changed {
		w.save()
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
func (w *Watcher) readLog(ctx context.Context, r repo, ref, file string, known bool) (int, bool) {
	fi, err := os.Stat(file)
	if err != nil {
		return 0, false
	}
	off, has := w.state.Offsets[file]
	if !has && !known {
		w.state.Offsets[file] = fi.Size()
		return 0, true
	}
	if fi.Size() < off {
		off = 0 // git rewrote the reflog; the ids drop the rows that came before
	}
	if fi.Size() == off {
		if !has {
			w.state.Offsets[file] = off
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
	w.state.Offsets[file] = off + int64(end) + 1
	return rows, true
}

// row maps one reflog line to a row. Lines of other kinds (branch, checkout, other fetches) give none.
func (w *Watcher) row(ctx context.Context, r repo, ref string, e entry) bool {
	var branch, remote string
	if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		branch = b
	} else if rest, ok := strings.CutPrefix(ref, "refs/remotes/"); ok {
		remote, branch, _ = strings.Cut(rest, "/")
	}
	if branch == "" || branch == "HEAD" || zero(e.new) {
		return false
	}
	msg := e.message
	p := map[string]any{"sha": e.new, "ref": ref}
	var kind, summary string
	switch {
	case remote != "":
		if !strings.HasPrefix(msg, "update by push") {
			return false
		}
		kind, summary = wire.KindGitPush, fmt.Sprintf("Pushed %s to %s", branch, remote)
		p["remote"] = remote
	case strings.HasPrefix(msg, "commit (merge)"):
		kind, summary = wire.KindGitMerge, ""
		p["mode"] = "merge"
	case strings.HasPrefix(msg, "commit") || strings.HasPrefix(msg, "cherry-pick") || strings.HasPrefix(msg, "revert"):
		kind = wire.KindGitCommit
	case strings.HasPrefix(msg, "rebase") && strings.Contains(msg, "(finish)"):
		kind, summary = wire.KindGitRebase, "Rebased "+branch
		if _, onto, ok := strings.Cut(msg, " onto "); ok {
			p["onto"] = strings.TrimSpace(onto)
			summary += " onto " + short(strings.TrimSpace(onto))
		}
	case strings.HasPrefix(msg, "merge ") || strings.HasPrefix(msg, "pull"):
		kind = wire.KindGitMerge
		from := "pull"
		if f, _, ok := strings.Cut(strings.TrimPrefix(msg, "merge "), ":"); ok && strings.HasPrefix(msg, "merge ") {
			from = f
		}
		p["branch"] = from
		p["mode"] = "merge"
		if strings.Contains(msg, "Fast-forward") {
			p["mode"] = "fastForward"
		} else if strings.Contains(msg, "rebase") {
			p["mode"] = "rebase"
		}
		summary = fmt.Sprintf("Merged %s into %s", from, branch)
	case fetchFF(msg, branch) != "":
		from := fetchFF(msg, branch)
		kind = wire.KindGitMerge
		p["branch"], p["mode"] = from, "fastForward"
		summary = fmt.Sprintf("Merged %s into %s", from, branch)
	case strings.HasPrefix(msg, "reset: moving to "):
		to := strings.TrimPrefix(msg, "reset: moving to ")
		kind, summary = wire.KindGitReset, fmt.Sprintf("Reset %s to %s", branch, short(to))
		p["to"] = to
	default:
		return false
	}
	wt := r.worktreeOf(branch)
	dir := cmp.Or(wt, r.gitdir)
	body, _ := w.git.Run(ctx, dir, "log", "-1", "--format=%B", e.new)
	subject, _, _ := strings.Cut(strings.TrimSpace(body), "\n")
	if subject != "" {
		p["subject"] = subject
	}
	if summary == "" {
		summary = cmp.Or(subject, "Commit on "+branch)
	}
	if wt != "" {
		p["worktree"] = wt
	}
	w.numstat(ctx, dir, e, p)
	if kind == wire.KindGitMerge && !zero(e.old) {
		p["from"] = e.old
	}
	if (kind == wire.KindGitMerge || kind == wire.KindGitPush) && !zero(e.old) {
		if n, err := w.git.Run(ctx, dir, "rev-list", "--count", e.old+".."+e.new); err == nil {
			if c, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
				p["commits"] = c
			}
		}
	}
	d := wire.EventDraft{ID: "git:" + e.new + ":" + ref, At: e.at, Kind: kind, ActorType: wire.ActorHuman, Actor: e.email, Via: "git", Summary: summary}
	if d.At.IsZero() {
		d.At = w.clock()
	}
	var sess wire.DaemonSession
	if s, ok := w.agent(wt, d.At); ok {
		sess = s
		d.ActorType, d.Actor, d.Via = wire.ActorAgent, "", "git"
	}
	d.Payload, _ = json.Marshal(p)
	if w.items != nil {
		h := events.Hint{SessionKey: sess.Key, Path: wt, Branch: branch, Message: body}
		if from, _ := p["branch"].(string); kind == wire.KindGitMerge && from != "" && from != "pull" {
			h.Branch = from // the merged branch names the item, not the base
		}
		d.Item = w.items.Item(h)
	}
	w.out.AddSession(ctx, sess.ID, d)
	if kind == wire.KindGitPush {
		p := Push{Dir: dir, Remote: remote, Branch: branch, Ref: ref, SHA: e.new, Old: e.old, Worktree: wt, Email: e.email, At: d.At, Agent: sess.ID != ""}
		for _, f := range w.onPush {
			f(ctx, p)
		}
	}
	return true
}

// fetchFF reads the reflog message of a fast-forward by git fetch <remote> <src>:<branch>. It gives <remote>/<src>,
// or "" for any other message. Git writes the whole command line, so options such as --quiet come first.
func fetchFF(msg, branch string) string {
	rest, ok := strings.CutPrefix(msg, "fetch ")
	if !ok {
		return ""
	}
	rest, ok = strings.CutSuffix(rest, ": fast-forward")
	if !ok {
		return ""
	}
	var words []string
	for _, w := range strings.Fields(rest) {
		if !strings.HasPrefix(w, "-") {
			words = append(words, w)
		}
	}
	if len(words) < 2 {
		return ""
	}
	for _, spec := range words[1:] {
		src, dst, ok := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		if ok && src != "" && strings.TrimPrefix(dst, "refs/heads/") == branch {
			return words[0] + "/" + strings.TrimPrefix(src, "refs/heads/")
		}
	}
	return ""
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
func (w *Watcher) agent(wt string, at time.Time) (wire.DaemonSession, bool) {
	if wt == "" || w.sessions == nil {
		return wire.DaemonSession{}, false
	}
	for _, s := range w.sessions.All() {
		if !(s.Cwd == wt || strings.HasPrefix(s.Cwd, wt+string(filepath.Separator))) {
			continue
		}
		if s.State == wire.PhaseWorking || !s.StateSince.Before(at) {
			return s, true
		}
	}
	return wire.DaemonSession{}, false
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
		w.worktreeRow(ctx, t, wire.KindWorktreeAdded, at, "Added worktree "+filepath.Base(t.Path))
		rows++
	}
	for _, t := range old {
		if !has[t.Path] {
			w.worktreeRow(ctx, t, wire.KindWorktreeRemoved, w.clock(), "Removed worktree "+filepath.Base(t.Path))
			rows++
		}
	}
	return rows
}

func (w *Watcher) worktreeRow(ctx context.Context, t worktree, kind string, at time.Time, summary string) {
	verb := strings.TrimPrefix(kind, "worktree.")
	d := wire.EventDraft{ID: "worktree:" + t.Path + ":" + verb + ":" + strconv.FormatInt(at.UnixMilli(), 10), At: at, Kind: kind,
		ActorType: wire.ActorHuman, Via: "git", Summary: summary}
	if kind == wire.KindWorktreeRemoved {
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
		d.Item = w.items.Item(events.Hint{Path: t.Path, Branch: t.Branch})
	}
	w.out.AddSession(ctx, "", d)
}

func (w *Watcher) save() {
	b, err := json.Marshal(w.state)
	if err != nil {
		return
	}
	if err := config.WriteFile(w.path, b, 0o600); err != nil {
		w.log.Warn("gitwatch: save the cursors", "err", err)
	}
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

func short(sha string) string {
	if len(sha) > 7 && strings.Trim(sha, "0123456789abcdef") == "" {
		return sha[:7]
	}
	return sha
}
