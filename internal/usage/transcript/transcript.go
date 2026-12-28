package transcript

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

// TranscriptHome is one source of stored session files. For OpenCode one entry covers both harnesses
// (one database).
type TranscriptHome struct {
	Harness agentwire.Harness
	Home    string
}

// transcriptState is the cursor and the last info of one session between two scans.
type transcriptState struct {
	Harness string                     `json:"harness"`
	Session string                     `json:"session"`
	Cursor  agentwire.TranscriptCursor `json:"cursor"`
	Size    int64                      `json:"size"`
	ModTime time.Time                  `json:"modTime"`
	Info    agentwire.TranscriptInfo   `json:"info"`
	// PromptKeys are the item keys of user prompts. EditKeys are the .wt/<KEY>/ keys of edit paths.
	PromptKeys []string `json:"promptKeys,omitempty"`
	EditKeys   []string `json:"editKeys,omitempty"`
	// Done is true after a read with Final. A quiet file is read once more to close an open turn.
	Done bool `json:"done,omitempty"`
}

// origin gives the span and usage id prefix of a harness. Both OpenCode harnesses use opencode.
func origin(h agentwire.Harness) string {
	switch h {
	case agentwire.Codex:
		return "codex"
	case agentwire.OMP:
		return "omp"
	case agentwire.OpenCode, agentwire.OpenCode2:
		return "opencode"
	}
	return string(h)
}

func transcriptFamily(h agentwire.Harness) string { return origin(h) }

func (c *Capture) transcriptHome(h agentwire.Harness) (string, bool) {
	for _, th := range c.o.Transcripts {
		if th.Harness == h || origin(th.Harness) == transcriptFamily(h) && transcriptFamily(h) != "" {
			return th.Home, true
		}
	}
	return "", false
}

func (c *Capture) hasTranscriptHome(harness string) bool {
	_, ok := c.transcriptHome(agentwire.Harness(harness))
	return ok
}

// transcriptSessionID gives the session id of a listed transcript. An omp sub-agent file has no id in its path,
// so the reader takes the id from the session line of the file.
func transcriptSessionID(t agentwire.Transcript) string {
	if t.ID != "" {
		return t.ID
	}
	if t.Harness == agentwire.OMP {
		f, err := os.Open(t.Path)
		if err != nil {
			return ""
		}
		defer f.Close()
		r := bufio.NewReader(f)
		for range 2 {
			line, err := r.ReadBytes('\n')
			var m struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			if json.Unmarshal(bytes.TrimSpace(line), &m) == nil && m.Type == "session" && m.ID != "" {
				return m.ID
			}
			if err != nil {
				break
			}
		}
	}
	return ""
}

func transcriptStateKey(t agentwire.Transcript) string {
	id := transcriptSessionID(t)
	if id == "" {
		return origin(t.Harness) + ":path:" + t.Path
	}
	return origin(t.Harness) + ":" + id
}

func transcriptChanged(t agentwire.Transcript, st transcriptState) bool {
	if t.Harness == agentwire.OpenCode || t.Harness == agentwire.OpenCode2 {
		return !t.ModTime.Equal(st.ModTime)
	}
	return t.Size != st.Size || !t.ModTime.Equal(st.ModTime)
}

func (c *Capture) scanTranscripts(ctx context.Context, idx ledgerIndex, backfill bool) error {
	since := c.o.Clock().Add(-cmp.Or(c.o.Backfill, 30*24*time.Hour))
	var errs []error
	for _, th := range c.o.Transcripts {
		list, err := agentwire.ListTranscripts(th.Harness, th.Home, since)
		if errors.Is(err, agentwire.ErrUnsupported) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("list %s transcripts: %w", th.Harness, err))
			continue
		}
		for _, t := range list {
			if ctx.Err() != nil {
				errs = append(errs, ctx.Err())
				return errors.Join(errs...)
			}
			if !c.due(t) {
				continue
			}
			if err := c.processTranscript(ctx, t, idx, backfill, false); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// quiet tells if the file did not change for quietFor.
func (c *Capture) quiet(t agentwire.Transcript) bool {
	return !t.ModTime.IsZero() && c.o.Clock().Sub(t.ModTime) >= quietFor
}

// due tells if a scan reads t: it is new, it changed, or it is quiet and has an open turn.
func (c *Capture) due(t agentwire.Transcript) bool {
	st, ok := c.state.Transcripts[transcriptStateKey(t)]
	quiet := c.quiet(t)
	return !ok || transcriptChanged(t, st) || quiet && !st.Done
}

// processTranscript reads a transcript from its stored cursor, writes its rows and spans, and stores the new
// state. final marks that the session is over, even before it is quiet. The caller holds c.mu.
func (c *Capture) processTranscript(ctx context.Context, t agentwire.Transcript, idx ledgerIndex, backfill, final bool) error {
	key := transcriptStateKey(t)
	next, evs, err := c.readTranscript(ctx, t, c.state.Transcripts[key], final)
	if err != nil {
		return fmt.Errorf("read %s: %w", t.Path, err)
	}
	newKey := key
	if next.Session != "" {
		newKey = origin(t.Harness) + ":" + next.Session
	}
	root := c.rootOf(next)
	c.link(t, next.Info, lastUserText(evs))
	var rows []usage.TokenUsage
	var spans []usage.AgentSpan
	// The rows of an oversire session of a different harness than Claude come from its visor.
	if t.Harness == agentwire.Claude || !c.skipVisor(ctx, root) {
		rows, spans = c.transcriptRows(t, next, evs, idx, backfill), c.transcriptSpans(t, next, evs, idx)
	}
	closed := closedToolEvents(spans, refusedSpans(t, next, evs))
	if err := c.writeRead(ctx, key, newKey, next, rows, spans, closed); err != nil {
		return fmt.Errorf("write the rows of %s: %w", t.Path, err)
	}
	c.storeTranscriptState(key, newKey, next)
	return nil
}

// readTranscript reads t from the cursor of st. It gives the new state and the events.
func (c *Capture) readTranscript(ctx context.Context, t agentwire.Transcript, st transcriptState, final bool) (transcriptState, []agentwire.TranscriptEvent, error) {
	isFinal := c.quiet(t) || final
	read, err := agentwire.ReadTranscript(ctx, t, st.Cursor, agentwire.TranscriptOptions{Final: isFinal, Text: true})
	if err != nil {
		return transcriptState{}, nil, err
	}
	next := transcriptState{
		Harness:    string(t.Harness),
		Session:    cmp.Or(read.Info.ID, t.ID),
		Cursor:     read.Cursor,
		Size:       t.Size,
		ModTime:    t.ModTime,
		Info:       read.Info,
		PromptKeys: slices.Clone(st.PromptKeys),
		EditKeys:   slices.Clone(st.EditKeys),
		Done:       isFinal,
	}
	updateTranscriptKeys(&next, read.Events)
	return next, read.Events, nil
}

func lastUserText(evs []agentwire.TranscriptEvent) string {
	text := ""
	for _, ev := range evs {
		if ev.Type == agentwire.EventUser {
			text = ev.Text
		}
	}
	return text
}

// writeRead writes the rows and the spans of a read with the new state of its file, in one transaction. The held
// spans that a tool span of the read holds go into it too.
func (c *Capture) writeRead(ctx context.Context, oldKey, key string, st transcriptState, rows []usage.TokenUsage,
	spans []usage.AgentSpan, closed []toolSpan) error {
	c.hmu.Lock()
	defer c.hmu.Unlock()
	children, rest := c.adopt(closed, c.held)
	err := c.o.Store.AppendRead(ctx, rows, c.validSpans(ctx, append(spans, children...)), func(tx *store.Tx) error {
		if len(children) > 0 {
			if err := c.o.DB.Docs(captureKind).PutTx(tx, heldID, rest); err != nil {
				return err
			}
		}
		return c.saveTranscriptTx(tx, oldKey, key, st)
	})
	if err == nil && len(children) > 0 {
		c.held = rest
	}
	return err
}

// refusedSpans gives the span ids of the tool calls that did not run.
func refusedSpans(t agentwire.Transcript, st transcriptState, evs []agentwire.TranscriptEvent) map[string]bool {
	refused := map[string]bool{}
	for _, ev := range evs {
		if ev.Type != agentwire.EventTool || ev.Tool == nil {
			continue
		}
		if ev.Refused || (t.Harness != agentwire.Claude && ev.Tool.Status == "failed") {
			refused[transcriptEventSpanID(t, st, ev)] = true
		}
	}
	return refused
}

func (c *Capture) storeTranscriptState(oldKey, newKey string, st transcriptState) {
	if oldKey != newKey {
		delete(c.state.Transcripts, oldKey)
	}
	c.state.Transcripts[newKey] = st
}

// updateTranscriptKeys takes the item keys of user prompts and the worktree keys of edit paths into the state.
func updateTranscriptKeys(st *transcriptState, evs []agentwire.TranscriptEvent) {
	for _, ev := range evs {
		switch ev.Type {
		case agentwire.EventUser:
			for _, k := range uniqueKeys(ev.Text) {
				if !contains(st.PromptKeys, k) {
					st.PromptKeys = append(st.PromptKeys, k)
				}
			}
		case agentwire.EventTool:
			if ev.Tool == nil {
				continue
			}
			for _, p := range ev.Tool.Paths {
				if m := editKey.FindStringSubmatch(filepath.ToSlash(p)); m != nil {
					if k := strings.ToUpper(m[1]); !contains(st.EditKeys, k) {
						st.EditKeys = append(st.EditKeys, k)
					}
				}
			}
		}
	}
}

// rootOf gives the root session id of a transcript. Info.Root wins; else it follows the stored parent states
// up to 8 steps. A parent that is not stored stops the walk: the last known parent is the session.
func (c *Capture) rootOf(st transcriptState) string {
	if st.Info.Root != "" {
		return st.Info.Root
	}
	cur := st
	for range 8 {
		parent := cur.Info.Parent
		if parent == "" {
			return cmp.Or(cur.Info.ID, st.Info.ID)
		}
		parentSt, ok := c.state.Transcripts[origin(agentwire.Harness(cur.Harness))+":"+parent]
		if !ok {
			return parent
		}
		if parentSt.Info.ID == "" {
			return parent
		}
		cur = parentSt
	}
	return cmp.Or(cur.Info.ID, st.Info.ID)
}

// isLinkHarness tells whether a harness can have an Orca session without a vendor session id
// that the transcript can link to it.
func isLinkHarness(harness string) bool {
	switch agentwire.Harness(harness) {
	case agentwire.OMP, agentwire.OpenCode, agentwire.OpenCode2:
		return true
	}
	return false
}

func isOpenCodeHarness(harness agentwire.Harness) bool {
	return harness == agentwire.OpenCode || harness == agentwire.OpenCode2
}

// link finds the Orca session in the book for a main omp or OpenCode transcript when the book
// does not know the vendor session id yet. One candidate links directly; two or more link only
// when the book prompt is a prefix of lastPrompt and only one candidate matches.
func (c *Capture) link(t agentwire.Transcript, info agentwire.TranscriptInfo, lastPrompt string) (session.DaemonSession, bool) {
	linker, id, ok := c.unlinked(t, info)
	if !ok {
		return session.DaemonSession{}, false
	}
	s, ok := matchSession(linker.Unlinked(string(t.Harness), info.Started, 2*time.Minute), info.Cwd, lastPrompt)
	if !ok || s.ID == "" || !linker.SetHarnessSession(s.ID, id) {
		return session.DaemonSession{}, false
	}
	s.HarnessSession = id
	return s, true
}

// unlinked gives the id of a main omp or OpenCode transcript that no session of the book has.
func (c *Capture) unlinked(t agentwire.Transcript, info agentwire.TranscriptInfo) (SessionLinker, string, bool) {
	if c.o.Sessions == nil || !isLinkHarness(string(t.Harness)) {
		return nil, "", false
	}
	id := cmp.Or(info.ID, transcriptSessionID(t))
	if id == "" || info.Parent != "" || info.Root != "" && info.Root != id {
		return nil, "", false
	}
	linker, ok := c.o.Sessions.(SessionLinker)
	if !ok {
		return nil, "", false
	}
	if isOpenCodeHarness(t.Harness) {
		if _, ok := linker.OrcaByHarness(id); ok {
			return nil, "", false
		}
	} else if _, ok := c.o.Sessions.ByHarness(id); ok {
		return nil, "", false
	}
	return linker, id, true
}

// matchSession gives the one candidate with the folder of the transcript and, of two or more, with its prompt.
func matchSession(candidates []session.DaemonSession, cwd, lastPrompt string) (session.DaemonSession, bool) {
	var matched []session.DaemonSession
	for _, s := range candidates {
		if linkFolderMatch(s.Cwd, cwd) {
			matched = append(matched, s)
		}
	}
	if len(matched) > 1 {
		lastPrompt = app.Clip(lastPrompt, session.MaxSessionPrompt)
		var keep []session.DaemonSession
		for _, s := range matched {
			if strings.HasPrefix(lastPrompt, s.Prompt) {
				keep = append(keep, s)
			}
		}
		matched = keep
	}
	if len(matched) != 1 {
		return session.DaemonSession{}, false
	}
	return matched[0], true
}

// linkFolderMatch tells whether the transcript cwd is the session cwd or under it.
func linkFolderMatch(sessionCwd, transcriptCwd string) bool {
	if sessionCwd == "" || transcriptCwd == "" {
		return false
	}
	a, b := filepath.Clean(sessionCwd), filepath.Clean(transcriptCwd)
	if a == b {
		return true
	}
	rel, err := filepath.Rel(a, b)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// linkFor reads the recent transcripts of s's harness so that a new transcript can link to s in the book.
// It gives the vendor session id of s when the book has one after the reads.
func (c *Capture) linkFor(ctx context.Context, s session.DaemonSession) (string, bool) {
	if s.StartedAt == nil || !isLinkHarness(s.Harness) {
		return "", false
	}
	h := agentwire.Harness(s.Harness)
	home, ok := c.transcriptHome(h)
	if !ok {
		return "", false
	}
	list, err := agentwire.ListTranscripts(h, home, s.StartedAt.Add(-2*time.Minute))
	if err != nil {
		return "", false
	}
	c.readForLink(ctx, list)
	if c.o.Sessions == nil {
		return "", false
	}
	if cur, ok := c.o.Sessions.Get(s.ID); ok && cur.HarnessSession != "" {
		return cur.HarnessSession, true
	}
	return "", false
}

// readForLink reads the due transcripts of list.
func (c *Capture) readForLink(ctx context.Context, list []agentwire.Transcript) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(ctx); err != nil {
		c.o.Log.DebugContext(ctx, "usage: link transcripts", "err", err)
		return
	}
	c.loadTools()
	idx := c.index()
	for _, t := range list {
		if ctx.Err() != nil {
			break
		}
		if !c.due(t) {
			continue
		}
		if err := c.processTranscript(ctx, t, idx, false, false); err != nil {
			c.o.Log.DebugContext(ctx, "usage: link transcript", "path", t.Path, "err", err)
		}
	}
	c.saveHeld(ctx)
}

// linkForWithin runs linkFor with the fill budget. A late read gives no link.
func (c *Capture) linkForWithin(ctx context.Context, s session.DaemonSession) (string, bool) {
	type result struct {
		id string
		ok bool
	}
	done := make(chan result, 1)
	c.inflight.Add(1)
	go func() {
		defer c.inflight.Done()
		id, ok := c.linkFor(ctx, s)
		done <- result{id, ok}
	}()
	select {
	case r := <-done:
		return r.id, r.ok
	case <-c.o.After(fillBudget):
		return "", false
	case <-ctx.Done():
		return "", false
	}
}

// skipVisor tells that a session belongs to the oversire runtime and its rows come from its visor.
func (c *Capture) skipVisor(ctx context.Context, harnessSession string) bool {
	if harnessSession == "" {
		return false
	}
	if c.o.Sessions != nil {
		if s, ok := c.o.Sessions.ByHarness(harnessSession); ok && s.Runtime == agent.RuntimeOversire {
			return true
		}
	}
	if c.o.Store != nil {
		if _, n, err := c.o.Store.UsageSum(ctx, usage.UsageSumFilter{Session: harnessSession, Subagent: "*", Runtime: agent.RuntimeOversire}); err == nil && n > 0 {
			return true
		}
	}
	return false
}

func transcriptEventSpanID(t agentwire.Transcript, st transcriptState, ev agentwire.TranscriptEvent) string {
	if t.Harness == agentwire.Claude {
		return "claude:" + ev.ID
	}
	return origin(t.Harness) + ":" + cmp.Or(st.Info.ID, st.Session, t.ID) + ":" + ev.ID
}

// claudeDelegates tells that the main Claude session has a subagent in the phase plan, spec check, work or review.
func claudeDelegates(path string) bool {
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	subs, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	for _, p := range subs {
		var meta struct {
			AgentType   string `json:"agentType"`
			Description string `json:"description"`
		}
		b, err := os.ReadFile(strings.TrimSuffix(p, ".jsonl") + ".meta.json")
		if err != nil || json.Unmarshal(b, &meta) != nil {
			continue
		}
		switch Classify(PhaseInput{Subagent: true, AgentType: meta.AgentType, Task: meta.Description}) {
		case usage.UsagePlan, usage.UsageSpecCheck, usage.UsageWork, usage.UsageReview:
			return true
		}
	}
	return false
}

// claudeWaits maps the tool call that started each subagent to the subagent id.
func claudeWaits(path string, subagent bool) map[string]string {
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	if subagent {
		dir = filepath.Dir(path)
	}
	subs, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	out := map[string]string{}
	for _, p := range subs {
		var meta struct {
			ToolUseID string `json:"toolUseId"`
		}
		b, err := os.ReadFile(strings.TrimSuffix(p, ".jsonl") + ".meta.json")
		if err != nil || json.Unmarshal(b, &meta) != nil || meta.ToolUseID == "" {
			continue
		}
		out[meta.ToolUseID] = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "agent-"), ".jsonl")
	}
	return out
}

// transcriptLane is what the rows and the spans of one transcript share.
type transcriptLane struct {
	t  agentwire.Transcript
	st transcriptState
	// root is the session of the rows. sub is the sub-agent, "" for the main session.
	root, sub, harness string
	s                  session.DaemonSession
	inBook             bool
	recs               []session.TicketSession
	delegates          bool
	// waits reads claudeWaits one time.
	waits func() map[string]string
}

func (c *Capture) lane(t agentwire.Transcript, st transcriptState, idx ledgerIndex) transcriptLane {
	l := transcriptLane{t: t, st: st, root: c.rootOf(st), harness: string(t.Harness)}
	if st.Info.ID != "" && st.Info.ID != l.root {
		l.sub = st.Info.ID
	}
	if c.o.Sessions != nil {
		l.s, l.inBook = c.o.Sessions.ByHarness(l.root)
	}
	if l.inBook && l.s.Harness != "" {
		l.harness = l.s.Harness
	}
	l.recs = idx[l.root]
	l.delegates = t.Harness == agentwire.Claude && l.sub == "" && claudeDelegates(t.Path)
	l.waits = sync.OnceValue(func() map[string]string { return claudeWaits(t.Path, l.sub != "") })
	return l
}

func (l transcriptLane) phase(role string) usage.UsagePhase {
	return Classify(PhaseInput{Subagent: l.sub != "", AgentType: l.st.Info.AgentType, Task: l.st.Info.Task, Role: role, Delegates: l.delegates})
}

// roleOf gives the role of the ledger record, else of the key of the book session.
func roleOf(rec *session.TicketSession, s session.DaemonSession, inBook bool) string {
	switch {
	case rec != nil:
		return rec.Role
	case inBook:
		return keyRole(s.Key)
	}
	return ""
}

// transcriptTie gives the item, the tie and the ledger record of a transcript event.
func (c *Capture) transcriptTie(l transcriptLane, at time.Time) (string, usage.SpanTie, *session.TicketSession) {
	st := l.st
	in := tieInput{At: at, Cwd: st.Info.Cwd, Branch: st.Info.Branch, Task: st.Info.Task, Session: l.s, InBook: l.inBook, Recs: l.recs,
		PromptKeys: st.PromptKeys, EditKeys: st.EditKeys}
	if sub := st.Info.ID != "" && st.Info.ID != l.root; sub {
		if rootSt, ok := c.state.Transcripts[origin(l.t.Harness)+":"+l.root]; ok {
			p := tieInput{At: at, Cwd: rootSt.Info.Cwd, Branch: rootSt.Info.Branch, Session: l.s, InBook: l.inBook, Recs: l.recs,
				PromptKeys: rootSt.PromptKeys, EditKeys: rootSt.EditKeys}
			in.Parent, _, _ = c.itemTie(p)
		}
	}
	return c.itemTie(in)
}

// transcriptRows gives one row for each model call of the events. An aside call gives a row too.
func (c *Capture) transcriptRows(t agentwire.Transcript, st transcriptState, evs []agentwire.TranscriptEvent, idx ledgerIndex, backfill bool) []usage.TokenUsage {
	l := c.lane(t, st, idx)
	login := sync.OnceValue(func() string {
		id, _ := c.o.Logins.LoginAccount(l.harness, agent.OriginHomeUser)
		return id
	})
	var out []usage.TokenUsage
	for _, ev := range evs {
		if ev.Type != agentwire.EventUsage || ev.Usage == nil || ev.At.IsZero() {
			continue
		}
		row := c.usageRow(l, ev)
		if row.ObservedAccount == "" && !backfill && c.o.Logins != nil {
			row.ObservedAccount = login()
		}
		c.tieRow(l, &row)
		out = append(out, row)
	}
	return out
}

// usageRow gives the row of a model call, with no login account and no item.
func (c *Capture) usageRow(l transcriptLane, ev agentwire.TranscriptEvent) usage.TokenUsage {
	u := ev.Usage
	row := usage.TokenUsage{ID: origin(l.t.Harness) + ":" + cmp.Or(u.MessageID, ev.ID), At: ev.At, Machine: c.o.Machine, Harness: l.harness,
		Model: cmp.Or(u.Model, l.st.Info.Model, "unknown"), Session: l.root,
		Tokens: countsOf(u.Input, u.Output, u.CacheRead, u.CacheCreation, u.CacheCreation5m, u.CacheCreation1h, u.Reasoning)}
	if l.sub != "" {
		row.Subagent, row.SubagentType, row.SubagentTask = l.sub, l.st.Info.AgentType, l.st.Info.Task
	}
	if l.inBook {
		row.Runtime, row.Agent, row.ObservedAccount = l.s.Runtime, l.s.Profile, l.s.Account
	}
	return row
}

// tieRow gives the row its item, role, phase and repo.
func (c *Capture) tieRow(l transcriptLane, row *usage.TokenUsage) {
	var rec *session.TicketSession
	if l.t.Harness == agentwire.Claude {
		info := l.st.Info
		row.Item, row.Tie, rec = c.item(messagePoint{At: row.At, Cwd: info.Cwd, Branch: info.Branch}, l.s, l.inBook, info.Task, l.recs)
	} else {
		row.Item, row.Tie, rec = c.transcriptTie(l, row.At)
	}
	row.Role = roleOf(rec, l.s, l.inBook)
	row.Phase = l.phase(row.Role)
	row.Repo = repoOf(l.st.Info.Cwd)
}

// transcriptSpans gives the model and tool spans of the events. An aside call gives no span.
func (c *Capture) transcriptSpans(t agentwire.Transcript, st transcriptState, evs []agentwire.TranscriptEvent, idx ledgerIndex) []usage.AgentSpan {
	l := c.lane(t, st, idx)
	var out []usage.AgentSpan
	var prevEnd time.Time
	for _, ev := range evs {
		r := c.eventSpan(l, ev, prevEnd)
		if r.ID == "" || r.End.IsZero() {
			if !ev.At.IsZero() {
				prevEnd = ev.At
			}
			continue
		}
		c.tieSpan(l, &r)
		if _, err := usage.NormalizeSpan(r); err != nil {
			c.o.Log.Warn("usage: skip a span", "err", err)
		} else {
			out = append(out, r)
		}
		if r.End.After(prevEnd) || prevEnd.IsZero() {
			prevEnd = r.End
		}
	}
	return out
}

// eventSpan gives the times and the kind of the span of an event. An event with no span gives the zero span.
// prevEnd is the start of a model call with no start.
func (c *Capture) eventSpan(l transcriptLane, ev agentwire.TranscriptEvent, prevEnd time.Time) usage.AgentSpan {
	switch {
	case ev.At.IsZero():
	case ev.Type == agentwire.EventUsage && ev.Usage != nil && !ev.Aside:
		return modelSpan(l, ev, prevEnd)
	case ev.Type == agentwire.EventTool && ev.Tool != nil:
		return c.toolCallSpan(l, ev)
	}
	return usage.AgentSpan{}
}

func modelSpan(l transcriptLane, ev agentwire.TranscriptEvent, prevEnd time.Time) usage.AgentSpan {
	start := ev.Start
	if start.IsZero() {
		start = prevEnd
	}
	if start.IsZero() || start.After(ev.At) {
		start = ev.At
	}
	return usage.AgentSpan{ID: transcriptEventSpanID(l.t, l.st, ev), Start: start, End: ev.At, Kind: usage.SpanModel, Sub: "response",
		Model: cmp.Or(ev.Usage.Model, l.st.Info.Model), OutputTokens: ev.Usage.Output, Turn: ev.Turn}
}

func (c *Capture) toolCallSpan(l transcriptLane, ev agentwire.TranscriptEvent) usage.AgentSpan {
	kind, sub, name := c.tools.Event(l.harness, l.st.Info.Cwd, *ev.Tool, ev.SubAgent)
	if l.t.Harness == agentwire.Claude && strings.HasPrefix(ev.ID, "wait:") && !ev.SubAgent {
		kind, sub = usage.SpanMachine, "background"
	}
	start := ev.Start
	if start.IsZero() || start.After(ev.At) {
		start = ev.At
	}
	r := usage.AgentSpan{ID: transcriptEventSpanID(l.t, l.st, ev), Start: start, End: ev.At, Kind: kind, Sub: sub, Name: name, Turn: ev.Turn}
	switch {
	case kind != usage.SpanSubagent:
	case l.t.Harness == agentwire.Claude:
		r.WaitsOn = l.waits()[ev.Tool.ID]
	case len(ev.SubSessions) == 1:
		r.WaitsOn = ev.SubSessions[0]
	}
	return r
}

// tieSpan gives the span its session, item, phase and repo.
func (c *Capture) tieSpan(l transcriptLane, r *usage.AgentSpan) {
	r.Machine, r.Harness, r.Session, r.Source = c.o.Machine, l.harness, l.root, usage.SpanTranscript
	if l.sub != "" {
		r.Subagent, r.SubagentType = l.sub, l.st.Info.AgentType
	}
	if l.inBook {
		r.Runtime, r.Agent = l.s.Runtime, l.s.Profile
	}
	item, tie, rec := c.transcriptTie(l, r.Start)
	r.Item, r.Tie = item, tie
	r.Phase = l.phase(roleOf(rec, l.s, l.inBook))
	r.Repo = repoOf(l.st.Info.Cwd)
}

// SyncTranscript reads now the main transcript and its known sub-agent transcripts. final names the session
// whose last events are final: "" the main session, a sub-agent session id, or "*" all sessions.
func (c *Capture) SyncTranscript(ctx context.Context, harness, harnessSession, final string) error {
	h := agentwire.Harness(harness)
	home, ok := c.transcriptHome(h)
	if !ok {
		return fmt.Errorf("usage sync: %w", agentwire.ErrUnsupported)
	}
	t, err := agentwire.FindTranscript(h, home, harnessSession)
	if err != nil {
		return fmt.Errorf("usage sync: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.load(ctx); err != nil {
		return fmt.Errorf("usage sync: %w", err)
	}
	c.loadTools()
	idx := c.index()
	var errs []error
	if err := c.processTranscript(ctx, t, idx, false, final == "" || final == "*"); err != nil {
		errs = append(errs, err)
	}
	subs, subErrs := c.subTranscripts(h, home, t, harnessSession, final)
	errs = append(errs, subErrs...)
	for _, sub := range subs {
		if err := c.processTranscript(ctx, sub.t, idx, false, final == "*" || final == sub.id); err != nil {
			errs = append(errs, err)
		}
	}
	c.saveHeld(ctx)
	return errors.Join(errs...)
}

// subTranscript is the transcript of a sub-agent with its session id.
type subTranscript struct {
	t  agentwire.Transcript
	id string
}

// subTranscripts gives the sub-agent transcripts that a sync of t reads. h and home are those of the sync.
// The caller holds c.mu.
func (c *Capture) subTranscripts(h agentwire.Harness, home string, t agentwire.Transcript, harnessSession, final string) ([]subTranscript, []error) {
	root := harnessSession
	if st, ok := c.state.Transcripts[origin(t.Harness)+":"+transcriptSessionID(t)]; ok {
		root = c.rootOf(st)
	}
	subs, errs := c.storedSubs(t, root, home)
	if t.Harness == agentwire.Claude {
		subs = appendClaudeSubs(subs, t.Path)
	}
	// A final sub-agent that is not in the list yet is read too.
	if final != "" && final != "*" && final != harnessSession && !hasSub(subs, final) {
		if subT, err := agentwire.FindTranscript(h, home, final); err == nil {
			subs = append(subs, subTranscript{t: subT, id: final})
		} else if !errors.Is(err, agentwire.ErrNoTranscript) {
			errs = append(errs, fmt.Errorf("usage sync: %w", err))
		}
	}
	return subs, errs
}

func hasSub(subs []subTranscript, id string) bool {
	return slices.ContainsFunc(subs, func(s subTranscript) bool { return s.id == id })
}

// storedSubs gives the transcripts of the sub-agents of root that the state knows. The caller holds c.mu.
func (c *Capture) storedSubs(t agentwire.Transcript, root, home string) (subs []subTranscript, errs []error) {
	for _, st := range c.state.Transcripts {
		if st.Session == "" || st.Session == root || st.Info.ID == root {
			continue
		}
		if origin(agentwire.Harness(st.Harness)) != origin(t.Harness) || c.rootOf(st) != root {
			continue
		}
		subH := agentwire.Harness(st.Harness)
		subHome, ok := c.transcriptHome(subH)
		if !ok {
			subHome = home
		}
		subT, err := agentwire.FindTranscript(subH, subHome, st.Session)
		if err != nil {
			if !errors.Is(err, agentwire.ErrNoTranscript) {
				errs = append(errs, fmt.Errorf("usage sync: %w", err))
			}
			continue
		}
		subs = append(subs, subTranscript{t: subT, id: st.Session})
	}
	return subs, errs
}

// appendClaudeSubs adds the sub-agent files of the Claude transcript at path that subs does not have.
func appendClaudeSubs(subs []subTranscript, path string) []subTranscript {
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	paths, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	for _, p := range paths {
		subT, err := agentwire.TranscriptAt(agentwire.Claude, p)
		if err != nil || subT.ID == "" || hasSub(subs, subT.ID) {
			continue
		}
		subs = append(subs, subTranscript{t: subT, id: subT.ID})
	}
	return subs
}
