package usage

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/runtime/oversire"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
)

const (
	scanEvery = 2 * time.Minute
	quietFor  = 10 * time.Minute
	saveEvery = time.Second
	// batchWindow groups the ledger records of one batch plan: they differ by milliseconds.
	batchWindow = 2 * time.Second
	appendChunk = wire.MaxUsageAppend
)

var taskKey = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-\d+\b`)

type RowStore interface {
	AppendUsage(ctx context.Context, rows []wire.TokenUsage) ([]wire.TokenUsage, error)
	UsageSum(ctx context.Context, f events.UsageSumFilter) (wire.TokenCounts, int, error)
	UsageModel(ctx context.Context, f events.UsageSumFilter) (string, error)
}

type SessionLookup interface {
	ByHarness(harnessSession string) (wire.DaemonSession, bool)
	Get(id string) (wire.DaemonSession, bool)
}

type LedgerIndex interface {
	BySession() (map[string][]ticket.SessionRecord, error)
}

type ItemPlaces interface {
	Item(h events.Hint) string
}

type LoginLookup interface {
	LoginAccount(harness, home string) (string, bool)
}

type CaptureOptions struct {
	Store    RowStore
	Sessions SessionLookup
	Ledger   LedgerIndex
	Places   ItemPlaces
	Logins   LoginLookup
	// Visor gives the totals of an oversire session. It can be nil.
	Visor   VisorUsageReader
	Machine string
	// Projects is ~/.claude/projects.
	Projects string
	// StatePath is <data>/usage-state.json.
	StatePath string
	Backfill  time.Duration
	Clock     func() time.Time
	// After is time.After. Tests replace it.
	After func(time.Duration) <-chan time.Time
	Log   *slog.Logger
}

type fileState struct {
	Offset  int64     `json:"offset"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`
}

type captureState struct {
	Backfilled time.Time            `json:"backfilled"`
	Files      map[string]fileState `json:"files"`
}

// Capture reads the Claude Code transcripts of the machine and writes the usage rows.
type Capture struct {
	o      CaptureOptions
	reader *digest.ClaudeReader
	kick   chan struct{}
	// inflight counts the Sync calls that Fill started and did not wait for.
	inflight sync.WaitGroup

	// vmu serializes the visor flushes. qmu guards visorQ.
	vmu       sync.Mutex
	qmu       sync.Mutex
	visorQ    []oversire.VisorTurn
	visorWake chan struct{}

	mu     sync.Mutex
	state  captureState
	loaded bool
	saved  time.Time
	dirty  bool
	metas  map[string]SubagentMeta
}

func NewCapture(o CaptureOptions) *Capture {
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.After == nil {
		o.After = time.After
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Capture{o: o, reader: digest.NewClaudeReader(o.Projects), kick: make(chan struct{}, 1),
		visorWake: make(chan struct{}, 1),
		metas:     map[string]SubagentMeta{}}
}

// Kick asks Run for a scan now. It never blocks.
func (c *Capture) Kick() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// Run reads the backfill once, then scans each 2 minutes and after each Kick. It returns when ctx is done.
func (c *Capture) Run(ctx context.Context) error {
	c.mu.Lock()
	c.load()
	backfilled := !c.state.Backfilled.IsZero()
	c.mu.Unlock()
	if !backfilled {
		if err := c.scan(ctx, true); err != nil {
			return c.finish(ctx, err)
		}
		c.mu.Lock()
		c.state.Backfilled = c.o.Clock().UTC()
		c.dirty = true
		c.saveLocked(true)
		c.mu.Unlock()
	}
	t := time.NewTicker(scanEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-c.kick:
		case <-c.visorWake:
			c.flushVisor(ctx)
			continue
		}
		if err := c.scan(ctx, false); err != nil && ctx.Err() == nil {
			c.o.Log.Warn("usage: scan the transcripts", "err", err)
		}
	}
}

func (c *Capture) finish(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// Sync reads now the main file and the subagent files of one session. final names the file whose last
// message is final: "" the main file, a subagent id, or "*" all files. The others keep their last message held.
func (c *Capture) Sync(ctx context.Context, harnessSession, final string) error {
	main, err := c.reader.Find(harnessSession)
	if err != nil {
		return fmt.Errorf("usage sync: %w", err)
	}
	dir := filepath.Join(filepath.Dir(main), strings.TrimSuffix(filepath.Base(main), ".jsonl"))
	project := filepath.Base(filepath.Dir(main))
	files := []ClaudeFile{{Path: main, Project: project, Session: harnessSession}}
	subs, _ := filepath.Glob(filepath.Join(dir, "subagents", "agent-*.jsonl"))
	for _, p := range subs {
		files = append(files, ClaudeFile{Path: p, Project: project, Session: harnessSession,
			Agent: strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "agent-"), ".jsonl")})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	idx := c.index()
	var errs []error
	for _, f := range files {
		st, err := os.Stat(f.Path)
		if err != nil {
			continue
		}
		f.Size, f.ModTime = st.Size(), st.ModTime()
		force := final == "*" || f.Agent == final
		if err := c.process(ctx, f, idx, false, force); err != nil {
			errs = append(errs, err)
		}
	}
	c.saveLocked(true)
	return errors.Join(errs...)
}

func (c *Capture) scan(ctx context.Context, backfill bool) error {
	files, err := ClaudeFiles(c.o.Projects, c.o.Clock().Add(-cmp.Or(c.o.Backfill, 30*24*time.Hour)))
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	idx := c.index()
	var errs []error
	for _, f := range files {
		if ctx.Err() != nil {
			break
		}
		if err := c.process(ctx, f, idx, backfill, false); err != nil {
			errs = append(errs, err)
		}
	}
	c.prune()
	c.saveLocked(true)
	return errors.Join(errs...)
}

// ledgerIndex is the ledger read once for a scan.
type ledgerIndex map[string][]ticket.SessionRecord

func (c *Capture) index() ledgerIndex {
	if c.o.Ledger == nil {
		return nil
	}
	m, err := c.o.Ledger.BySession()
	if err != nil {
		c.o.Log.Warn("usage: read the ticket ledger", "err", err)
	}
	return m
}

func (c *Capture) process(ctx context.Context, f ClaudeFile, idx ledgerIndex, backfill, force bool) error {
	st := c.state.Files[f.Path]
	if f.Size < st.Offset {
		st = fileState{}
	}
	quiet := c.o.Clock().Sub(f.ModTime) >= quietFor
	held := st.Offset < st.Size
	if f.Size == st.Size && f.ModTime.Equal(st.ModTime) && (!held || !(quiet || force)) {
		return nil
	}
	final := quiet || force
	fh, err := os.Open(f.Path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer fh.Close()
	if _, err := fh.Seek(st.Offset, io.SeekStart); err != nil {
		return err
	}
	msgs, used, err := ReadClaude(io.LimitReader(fh, f.Size-st.Offset), final)
	if err != nil {
		return fmt.Errorf("read %s: %w", f.Path, err)
	}
	if err := c.appendRows(ctx, c.rows(f, msgs, idx, backfill)); err != nil {
		return fmt.Errorf("write usage of %s: %w", f.Path, err)
	}
	c.state.Files[f.Path] = fileState{Offset: st.Offset + used, Size: f.Size, ModTime: f.ModTime}
	c.dirty = true
	c.saveLocked(false)
	return nil
}

func (c *Capture) appendRows(ctx context.Context, rows []wire.TokenUsage) error {
	for i := 0; i < len(rows); i += appendChunk {
		if _, err := c.o.Store.AppendUsage(ctx, rows[i:min(i+appendChunk, len(rows))]); err != nil {
			return err
		}
	}
	return nil
}

func (c *Capture) rows(f ClaudeFile, msgs []ClaudeMessage, idx ledgerIndex, backfill bool) []wire.TokenUsage {
	if len(msgs) == 0 {
		return nil
	}
	var meta SubagentMeta
	if f.Agent != "" {
		meta = c.meta(f.Path)
	}
	delegates := f.Agent == "" && c.delegates(f)
	type known struct {
		s  wire.DaemonSession
		ok bool
	}
	book := map[string]known{}
	var login string
	var loginDone bool
	out := make([]wire.TokenUsage, 0, len(msgs))
	for _, m := range msgs {
		session := cmp.Or(m.Session, f.Session)
		k, seen := book[session]
		if !seen && c.o.Sessions != nil {
			k.s, k.ok = c.o.Sessions.ByHarness(session)
			book[session] = k
		}
		agent := cmp.Or(f.Agent, m.Agent)
		u := wire.TokenUsage{ID: "claude:" + m.ID, At: m.At, Machine: c.o.Machine, Harness: digest.Claude, Model: m.Model,
			Session: session, Tokens: m.Tokens, Subagent: agent}
		if agent != "" {
			u.SubagentType, u.SubagentTask = meta.AgentType, meta.Description
		}
		if k.ok {
			u.Runtime, u.Agent, u.ObservedAccount = k.s.Runtime, k.s.Profile, k.s.Account
		}
		if u.ObservedAccount == "" && !backfill && c.o.Logins != nil {
			if !loginDone {
				login, _ = c.o.Logins.LoginAccount(digest.Claude, wire.OriginHomeUser)
				loginDone = true
			}
			u.ObservedAccount = login
		}
		var rec *ticket.SessionRecord
		u.Item, rec = c.item(m, k.s, k.ok, meta.Description, idx[session])
		switch {
		case rec != nil:
			u.Role = rec.Role
		case k.ok:
			u.Role = keyRole(k.s.Key)
		}
		u.Repo = repoOf(m.Cwd)
		u.Phase = Classify(PhaseInput{Subagent: agent != "", AgentType: meta.AgentType, Task: meta.Description, Role: u.Role,
			Delegates: delegates})
		out = append(out, u)
	}
	return out
}

// item finds the item of a message: the task key, the ledger, the book session, the cwd.
// It also gives the ledger record that it used, for the role.
func (c *Capture) item(m ClaudeMessage, s wire.DaemonSession, inBook bool, task string, recs []ticket.SessionRecord) (string, *ticket.SessionRecord) {
	if keys := uniqueKeys(task); len(keys) == 1 {
		return keys[0], ledgerRecord(recs, m.At)
	}
	rec := ledgerRecord(recs, m.At)
	if rec != nil {
		var distinct []string
		for _, r := range recs {
			if !r.At.After(m.At) && rec.At.Sub(r.At) <= batchWindow && !contains(distinct, r.Key) {
				distinct = append(distinct, r.Key)
			}
		}
		if len(distinct) == 1 {
			return rec.Key, rec
		}
	}
	if c.o.Places == nil {
		return "", rec
	}
	if inBook {
		if k := c.o.Places.Item(events.Hint{SessionKey: s.Key, Path: s.Cwd, Branch: s.Branch}); k != "" {
			return k, rec
		}
	}
	return c.o.Places.Item(events.Hint{Path: m.Cwd, Branch: m.Branch}), rec
}

// ledgerRecord gives the newest record that is not after at. A batch of records gives the newest of the batch.
func ledgerRecord(recs []ticket.SessionRecord, at time.Time) *ticket.SessionRecord {
	var best *ticket.SessionRecord
	for i := range recs {
		if !recs[i].At.After(at) && (best == nil || !recs[i].At.Before(best.At)) {
			best = &recs[i]
		}
	}
	return best
}

func uniqueKeys(s string) []string {
	var out []string
	for _, k := range taskKey.FindAllString(s, -1) {
		if !contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func keyRole(key string) string {
	p, _, _ := strings.Cut(key, ":")
	switch p {
	case "work", "plan", "refine", "enhance", "fix", "review":
		return p
	}
	return ""
}

func (c *Capture) meta(jsonl string) SubagentMeta {
	if m, ok := c.metas[jsonl]; ok {
		return m
	}
	m, err := ReadSubagentMeta(jsonl)
	if err == nil {
		c.metas[jsonl] = m
	}
	return m
}

// delegates tells that the main session has a subagent in the phase plan, spec check, work or review.
func (c *Capture) delegates(f ClaudeFile) bool {
	dir := filepath.Join(filepath.Dir(f.Path), strings.TrimSuffix(filepath.Base(f.Path), ".jsonl"), "subagents")
	subs, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	for _, p := range subs {
		m := c.meta(p)
		switch Classify(PhaseInput{Subagent: true, AgentType: m.AgentType, Task: m.Description}) {
		case wire.UsagePlan, wire.UsageSpecCheck, wire.UsageWork, wire.UsageReview:
			return true
		}
	}
	return false
}

var wtRoot = regexp.MustCompile(`^(.*/\.wt/[A-Za-z][A-Za-z0-9_]*-\d+)(?:/|$)`)

// repoOf gives the git root of a cwd under .wt/<KEY>/, else the cwd.
func repoOf(cwd string) string {
	m := wtRoot.FindStringSubmatch(filepath.ToSlash(cwd))
	if m == nil {
		return cwd
	}
	for d := cwd; len(d) > len(m[1]); d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
	}
	return cwd
}

func (c *Capture) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	c.state = captureState{Files: map[string]fileState{}}
	b, err := os.ReadFile(c.o.StatePath)
	if err != nil {
		return
	}
	if err := json.Unmarshal(b, &c.state); err != nil || c.state.Files == nil {
		c.o.Log.Warn("usage: the state file is not valid, the read starts again", "err", err)
		c.state = captureState{Files: map[string]fileState{}}
	}
}

func (c *Capture) prune() {
	old := c.o.Clock().Add(-2 * cmp.Or(c.o.Backfill, 30*24*time.Hour))
	for p, st := range c.state.Files {
		if st.ModTime.Before(old) {
			delete(c.state.Files, p)
			c.dirty = true
		}
	}
}

func (c *Capture) saveLocked(force bool) {
	if !c.dirty || c.o.StatePath == "" {
		return
	}
	now := c.o.Clock()
	if !force && now.Sub(c.saved) < saveEvery {
		return
	}
	b, err := json.Marshal(c.state)
	if err == nil {
		err = writeFile(c.o.StatePath, b)
	}
	if err != nil {
		c.o.Log.Warn("usage: save the state", "err", err)
		return
	}
	c.saved, c.dirty = now, false
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
