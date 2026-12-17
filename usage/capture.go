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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/runtime/oversire"
	"github.com/oversire/cli/spankind"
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
	AppendSpans(ctx context.Context, rows []wire.AgentSpan) ([]wire.AgentSpan, error)
	Spans(ctx context.Context, f events.SpanFilter) ([]wire.AgentSpan, int64, bool, error)
}

type SessionLookup interface {
	ByHarness(harnessSession string) (wire.DaemonSession, bool)
	Get(id string) (wire.DaemonSession, bool)
}

// SessionLinker is the part of the session book that links an Orca session to its vendor session id.
type SessionLinker interface {
	Unlinked(harness string, at time.Time, within time.Duration) []wire.DaemonSession
	SetHarnessSession(id, harnessSession string) bool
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
	// ClaudeJSON is ~/.claude.json. It names the MCP servers that are remote.
	ClaudeJSON string
	// Transcripts are the stored-session homes of Codex, omp and OpenCode.
	Transcripts []TranscriptHome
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
	// Spans is the span state at Offset.
	Spans *SpanCarry `json:"spans,omitempty"`
}

type captureState struct {
	Backfilled time.Time `json:"backfilled"`
	// SpansBackfilled is the time of the one read from the start of each file, for the spans of old sessions.
	SpansBackfilled time.Time            `json:"spansBackfilled,omitzero"`
	Files           map[string]fileState `json:"files"`
	// TranscriptsBackfilled is the time of the one read of the stored session files for the backfill window.
	TranscriptsBackfilled time.Time `json:"transcriptsBackfilled,omitzero"`
	// Transcripts is the cursor and info of each stored session, keyed by <origin>:<session id>.
	Transcripts map[string]transcriptState `json:"transcripts,omitempty"`
	// VisorSeq is the seq of the last span read for each oversire session.
	VisorSeq map[string]uint64 `json:"visorSeq,omitempty"`
	// Held are the hook and command spans that wait for the tool span that holds them.
	Held []heldSpan `json:"held,omitempty"`
}

// Capture reads the session files of the machine (Claude, Codex, omp, OpenCode) and writes the usage and span rows.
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
	// spanQ holds the spans of AddSpans until flushSpans (guarded by qmu).
	spanQ    []wire.AgentSpan
	spanWake chan struct{}
	// hmu guards held and heldDirty. Take it after mu, never before.
	hmu       sync.Mutex
	held      []heldSpan
	heldDirty bool

	mu     sync.Mutex
	state  captureState
	loaded bool
	saved  time.Time
	dirty  bool
	metas  map[string]SubagentMeta
	// tools has the MCP servers of this scan.
	tools spankind.Tools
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
		visorWake: make(chan struct{}, 1), spanWake: make(chan struct{}, 1),
		metas: map[string]SubagentMeta{}}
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
	spansBackfilled := !c.state.SpansBackfilled.IsZero()
	transcriptsBackfilled := !c.state.TranscriptsBackfilled.IsZero()
	c.mu.Unlock()
	if !backfilled || !spansBackfilled || !transcriptsBackfilled {
		// A first backfill reads each file from the start. An older state reads each file again, for the spans.
		// Its usage rows are repeats, and the store drops them; only the rows after the old offset are new and live.
		if err := c.scan(ctx, !backfilled || !transcriptsBackfilled, backfilled); err != nil {
			return c.finish(ctx, err)
		}
		c.mu.Lock()
		now := c.o.Clock().UTC()
		if !backfilled {
			c.state.Backfilled = now
		}
		if !spansBackfilled {
			c.state.SpansBackfilled = now
		}
		if !transcriptsBackfilled {
			c.state.TranscriptsBackfilled = now
		}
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
		case <-c.spanWake:
			c.flushSpans(ctx)
			continue
		}
		if err := c.scan(ctx, false, false); err != nil && ctx.Err() == nil {
			c.o.Log.Warn("usage: scan the transcripts", "err", err)
		}
		c.writeHeld(ctx)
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
	c.loadTools()
	idx := c.index()
	var errs []error
	for _, f := range files {
		st, err := os.Stat(f.Path)
		if err != nil {
			continue
		}
		f.Size, f.ModTime = st.Size(), st.ModTime()
		force := final == "*" || f.Agent == final
		if err := c.process(ctx, f, idx, false, force, false); err != nil {
			errs = append(errs, err)
		}
	}
	c.saveLocked(true)
	return errors.Join(errs...)
}

// scan reads the changed files. With rescan it reads each file of the backfill window from the start.
func (c *Capture) scan(ctx context.Context, backfill, rescan bool) error {
	files, err := ClaudeFiles(c.o.Projects, c.o.Clock().Add(-cmp.Or(c.o.Backfill, 30*24*time.Hour)))
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	c.loadTools()
	idx := c.index()
	var errs []error
	for _, f := range files {
		if ctx.Err() != nil {
			break
		}
		if err := c.process(ctx, f, idx, backfill, false, rescan); err != nil {
			errs = append(errs, err)
		}
	}
	if err := c.scanTranscripts(ctx, idx, backfill); err != nil {
		errs = append(errs, err)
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

// process reads a file from the stored offset with the stored span state. With rescan it reads from the start.
func (c *Capture) process(ctx context.Context, f ClaudeFile, idx ledgerIndex, backfill, force, rescan bool) error {
	st := c.state.Files[f.Path]
	if rescan || f.Size < st.Offset {
		st = fileState{}
	}
	quiet := c.o.Clock().Sub(f.ModTime) >= quietFor
	held := st.Offset < st.Size
	if !rescan && f.Size == st.Size && f.ModTime.Equal(st.ModTime) && (!held || !(quiet || force)) {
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
	var carry SpanCarry
	if st.Spans != nil {
		carry = *st.Spans
	}
	carry.Subagent = f.Agent != ""
	res, err := ReadClaudeAll(io.LimitReader(fh, f.Size-st.Offset), final, carry, c.tools)
	if err != nil {
		return fmt.Errorf("read %s: %w", f.Path, err)
	}
	if err := c.appendRows(ctx, c.rows(f, res.Msgs, idx, backfill)); err != nil {
		return fmt.Errorf("write usage of %s: %w", f.Path, err)
	}
	spans := c.spanRows(f, res.Spans, res.Carry, idx)
	if err := c.appendSpans(ctx, spans); err != nil {
		return fmt.Errorf("write spans of %s: %w", f.Path, err)
	}
	c.adoptHeld(ctx, closedTools(spans, res.Spans))
	c.state.Files[f.Path] = fileState{Offset: st.Offset + res.Used, Size: f.Size, ModTime: f.ModTime, Spans: &res.Carry}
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
		u.Item, u.Tie, rec = c.item(m, k.s, k.ok, meta.Description, idx[session])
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

// spanRows makes the span rows of a file. carry is the span state after the read: it gives the prompt keys and
// the edit keys. A subagent span with no other clue gets the item of the main session at its time.
func (c *Capture) spanRows(f ClaudeFile, spans []ClaudeSpan, carry SpanCarry, idx ledgerIndex) []wire.AgentSpan {
	if len(spans) == 0 {
		return nil
	}
	var meta SubagentMeta
	var main *SpanCarry
	if f.Agent != "" {
		meta = c.meta(f.Path)
		main = c.state.Files[filepath.Dir(filepath.Dir(f.Path))+".jsonl"].Spans
	}
	delegates := f.Agent == "" && c.delegates(f)
	var s wire.DaemonSession
	var inBook bool
	if c.o.Sessions != nil {
		s, inBook = c.o.Sessions.ByHarness(f.Session)
	}
	recs := idx[f.Session]
	var waits map[string]string
	out := make([]wire.AgentSpan, 0, len(spans))
	for _, sp := range spans {
		in := tieInput{At: sp.Start, Cwd: sp.Cwd, Branch: sp.Branch, Task: meta.Description, Session: s, InBook: inBook,
			Recs: recs, PromptKeys: carry.PromptKeys, EditKeys: carry.EditKeys}
		if f.Agent != "" {
			p := tieInput{At: sp.Start, Cwd: sp.Cwd, Branch: sp.Branch, Session: s, InBook: inBook, Recs: recs}
			if main != nil {
				p.Cwd, p.Branch, p.EditKeys = cmp.Or(main.Cwd, sp.Cwd), cmp.Or(main.Branch, sp.Branch), main.EditKeys
			}
			in.Parent, _, _ = c.itemTie(p)
		}
		item, tie, rec := c.itemTie(in)
		r := wire.AgentSpan{ID: sp.ID, Start: sp.Start, End: sp.End, Machine: c.o.Machine, Harness: digest.Claude, Session: f.Session,
			Kind: sp.Kind, Sub: sp.Sub, Name: sp.Name, Source: wire.SpanTranscript, Subagent: f.Agent, Model: sp.Model, Turn: sp.Turn,
			WaitsOn: sp.WaitsOn, OutputTokens: sp.OutputTokens, Item: item, Tie: tie, Repo: repoOf(sp.Cwd)}
		if f.Agent != "" {
			r.SubagentType = meta.AgentType
		}
		if sp.Kind == wire.SpanSubagent && r.WaitsOn == "" && sp.ToolUseID != "" {
			if waits == nil {
				waits = c.waits(f)
			}
			r.WaitsOn = waits[sp.ToolUseID]
		}
		var role string
		switch {
		case rec != nil:
			role = rec.Role
		case inBook:
			role = keyRole(s.Key)
		}
		if inBook {
			r.Runtime, r.Agent = s.Runtime, s.Profile
		}
		r.Phase = Classify(PhaseInput{Subagent: f.Agent != "", AgentType: meta.AgentType, Task: meta.Description, Role: role,
			Delegates: delegates})
		if _, err := events.NormalizeSpan(r); err != nil {
			c.o.Log.Warn("usage: skip a span", "err", err)
			continue
		}
		out = append(out, r)
	}
	return out
}

// waits maps the tool call that started each subagent of a session to the subagent id.
func (c *Capture) waits(f ClaudeFile) map[string]string {
	dir := filepath.Join(strings.TrimSuffix(f.Path, ".jsonl"), "subagents")
	if f.Agent != "" {
		dir = filepath.Dir(f.Path)
	}
	subs, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	out := map[string]string{}
	for _, p := range subs {
		if m := c.meta(p); m.ToolUseID != "" {
			out[m.ToolUseID] = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "agent-"), ".jsonl")
		}
	}
	return out
}

func (c *Capture) appendSpans(ctx context.Context, rows []wire.AgentSpan) error {
	for i := 0; i < len(rows); i += wire.MaxSpanAppend {
		if _, err := c.o.Store.AppendSpans(ctx, rows[i:min(i+wire.MaxSpanAppend, len(rows))]); err != nil {
			return err
		}
	}
	return nil
}

// loadTools reads the MCP servers once for a scan.
func (c *Capture) loadTools() {
	k := LoadMCPKinds(c.o.ClaudeJSON)
	c.tools = spankind.Tools{Remote: k.Remote}
}

// item finds the item of a message with the rules of itemTie, with no prompt keys, no edit keys and no parent.
// It also gives the tie and the ledger record that it used, for the role.
func (c *Capture) item(m ClaudeMessage, s wire.DaemonSession, inBook bool, task string, recs []ticket.SessionRecord) (string, wire.SpanTie, *ticket.SessionRecord) {
	return c.itemTie(tieInput{At: m.At, Cwd: m.Cwd, Branch: m.Branch, Task: task, Session: s, InBook: inBook, Recs: recs})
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
	c.state = captureState{Files: map[string]fileState{}, Transcripts: map[string]transcriptState{}}
	// The spans that came before the load stay after the spans of the file.
	defer func() {
		c.hmu.Lock()
		c.held = append(c.state.Held, c.held...)
		c.hmu.Unlock()
	}()
	b, err := os.ReadFile(c.o.StatePath)
	if err != nil {
		return
	}
	if err := json.Unmarshal(b, &c.state); err != nil || c.state.Files == nil {
		c.o.Log.Warn("usage: the state file is not valid, the read starts again", "err", err)
		c.state = captureState{Files: map[string]fileState{}, Transcripts: map[string]transcriptState{}}
	}
	if c.state.Transcripts == nil {
		c.state.Transcripts = map[string]transcriptState{}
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
	for p, st := range c.state.Transcripts {
		if st.ModTime.Before(old) {
			delete(c.state.Transcripts, p)
			c.dirty = true
		}
	}
}

func (c *Capture) saveLocked(force bool) {
	c.hmu.Lock()
	if c.heldDirty {
		c.dirty, c.heldDirty = true, false
	}
	c.state.Held = slices.Clone(c.held)
	c.hmu.Unlock()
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
