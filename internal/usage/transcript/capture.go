// Package transcript reads the session files and the visor turns of the machine and writes the usage and span rows.
package transcript

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/spankind"
	"github.com/oversire/cli/internal/usage"
)

const (
	scanEvery = 2 * time.Minute
	quietFor  = 10 * time.Minute
	// batchWindow groups the ledger records of one batch plan: they differ by milliseconds.
	batchWindow = 2 * time.Second
	appendChunk = usage.MaxUsageAppend
)

var (
	taskKey = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-\d+\b`)
	editKey = regexp.MustCompile(`/\.wt/([A-Za-z][A-Za-z0-9_]*-\d+)/`)
)

type RowStore interface {
	AppendUsage(ctx context.Context, rows []usage.TokenUsage) ([]usage.TokenUsage, error)
	UsageSum(ctx context.Context, f usage.UsageSumFilter) (usage.TokenCounts, int, error)
	UsageModel(ctx context.Context, f usage.UsageSumFilter) (string, error)
	AppendSpans(ctx context.Context, rows []usage.AgentSpan) ([]usage.AgentSpan, error)
	Spans(ctx context.Context, f usage.SpanFilter) ([]usage.AgentSpan, int64, bool, error)
	// AppendRead writes the rows, the spans and what save writes in one transaction.
	AppendRead(ctx context.Context, rows []usage.TokenUsage, spans []usage.AgentSpan, save func(*store.Tx) error) error
}

type SessionLookup interface {
	ByHarness(harnessSession string) (session.DaemonSession, bool)
	Get(id string) (session.DaemonSession, bool)
}

// SessionLinker is the part of the session book that links an Orca session to its vendor session id.
type SessionLinker interface {
	Unlinked(harness string, at time.Time, within time.Duration) []session.DaemonSession
	SetHarnessSession(id, harnessSession string) bool
	OrcaByHarness(harnessSession string) (session.DaemonSession, bool)
}

type LedgerIndex interface {
	BySession() (map[string][]session.TicketSession, error)
}

type ItemPlaces interface {
	Item(h event.Hint) string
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
	// Projects is ~/.claude/projects. It gives the Claude transcript home when Transcripts has no Claude home.
	Projects string
	// ClaudeJSON is ~/.claude.json. It names the MCP servers that are remote.
	ClaudeJSON string
	// Transcripts are the stored-session homes of Claude, Codex, omp and OpenCode.
	Transcripts []TranscriptHome
	// DB is telemetry.db, the file of Store. It holds the state of the capture.
	DB       *store.DB
	Backfill time.Duration
	Clock    func() time.Time
	// After is time.After. Tests replace it.
	After func(time.Duration) <-chan time.Time
	Log   *slog.Logger
}

// Capture reads the session files of the machine (Claude, Codex, omp, OpenCode) and writes the usage and span rows.
type Capture struct {
	o    CaptureOptions
	kick chan struct{}
	// inflight counts the Sync calls that Fill started and did not wait for.
	inflight sync.WaitGroup

	// vmu serializes the visor flushes. qmu guards visorQ.
	vmu       sync.Mutex
	qmu       sync.Mutex
	visorQ    []session.VisorTurn
	visorWake chan struct{}
	// spanQ holds the spans of AddSpans until flushSpans (guarded by qmu).
	spanQ    []usage.AgentSpan
	spanWake chan struct{}
	// hmu guards held and heldDirty. Take it after mu, never before.
	hmu       sync.Mutex
	held      []heldSpan
	heldDirty bool

	mu     sync.Mutex
	state  captureState
	loaded bool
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
	if o.Projects != "" && !hasTranscriptHome(o.Transcripts, agentwire.Claude) {
		o.Transcripts = append(slices.Clone(o.Transcripts), TranscriptHome{Harness: agentwire.Claude, Home: filepath.Dir(o.Projects)})
	}
	return &Capture{o: o, kick: make(chan struct{}, 1),
		visorWake: make(chan struct{}, 1), spanWake: make(chan struct{}, 1)}
}

// hasTranscriptHome tells if the homes have one for the harness family.
func hasTranscriptHome(homes []TranscriptHome, h agentwire.Harness) bool {
	for _, th := range homes {
		if th.Harness == h || origin(th.Harness) == origin(h) {
			return true
		}
	}
	return false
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
	if err := c.firstRead(ctx); err != nil {
		return c.finish(ctx, err)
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
			c.o.Log.WarnContext(ctx, "usage: scan the transcripts", "err", err)
		}
		c.writeHeld(ctx)
	}
}

// firstRead reads the backfills that the state does not have.
func (c *Capture) firstRead(ctx context.Context) error {
	c.mu.Lock()
	err := c.load(ctx)
	backfilled := !c.state.Backfilled.IsZero()
	spansBackfilled := !c.state.SpansBackfilled.IsZero()
	transcriptsBackfilled := !c.state.TranscriptsBackfilled.IsZero()
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if backfilled && spansBackfilled && transcriptsBackfilled {
		return nil
	}
	// A first backfill reads each file from the start. An older state reads each file again, for the spans.
	// Its usage rows are repeats, and the store drops them; only the rows after the old offset are new and live.
	if err := c.scan(ctx, !backfilled || !transcriptsBackfilled, backfilled); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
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
	if err := c.o.DB.Docs(captureKind).Put(context.WithoutCancel(ctx), backfillID, c.state.backfillTimes); err != nil {
		c.o.Log.WarnContext(ctx, "usage: save the state", "err", err)
	}
	return nil
}

func (c *Capture) finish(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// Sync reads now the main transcript and its known subagent transcripts of a Claude session. final names
// the session whose last events are final: "" the main file, a subagent id, or "*" all files.
func (c *Capture) Sync(ctx context.Context, harnessSession, final string) error {
	return c.SyncTranscript(ctx, string(agentwire.Claude), harnessSession, final)
}

// scan reads the changed stored-session files.
func (c *Capture) scan(ctx context.Context, backfill, rescan bool) error {
	_ = rescan
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(ctx); err != nil {
		return err
	}
	c.loadTools()
	idx := c.index()
	errs := []error{c.scanTranscripts(ctx, idx, backfill)}
	c.prune(ctx)
	c.saveHeld(ctx)
	return errors.Join(errs...)
}

// ledgerIndex is the ledger read once for a scan.
type ledgerIndex map[string][]session.TicketSession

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

func (c *Capture) appendRows(ctx context.Context, rows []usage.TokenUsage) error {
	for i := 0; i < len(rows); i += appendChunk {
		if _, err := c.o.Store.AppendUsage(ctx, rows[i:min(i+appendChunk, len(rows))]); err != nil {
			return err
		}
	}
	return nil
}

func (c *Capture) appendSpans(ctx context.Context, rows []usage.AgentSpan) error {
	for i := 0; i < len(rows); i += usage.MaxSpanAppend {
		if _, err := c.o.Store.AppendSpans(ctx, rows[i:min(i+usage.MaxSpanAppend, len(rows))]); err != nil {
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

// messagePoint holds the place in the transcript of a visor turn.
type messagePoint struct {
	At          time.Time
	Cwd, Branch string
}

// item finds the item of a point with the rules of itemTie, with no prompt keys, no edit keys and no parent.
// It also gives the tie and the ledger record that it used, for the role.
func (c *Capture) item(p messagePoint, s session.DaemonSession, inBook bool, task string, recs []session.TicketSession) (string, usage.SpanTie, *session.TicketSession) {
	return c.itemTie(tieInput{At: p.At, Cwd: p.Cwd, Branch: p.Branch, Task: task, Session: s, InBook: inBook, Recs: recs})
}

// ledgerRecord gives the newest record that is not after at. A batch of records gives the newest of the batch.
func ledgerRecord(recs []session.TicketSession, at time.Time) *session.TicketSession {
	var best *session.TicketSession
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
