package usage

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
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/wire"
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
			key := transcriptStateKey(t)
			st, ok := c.state.Transcripts[key]
			quiet := !t.ModTime.IsZero() && c.o.Clock().Sub(t.ModTime) >= quietFor
			if ok && !transcriptChanged(t, st) && !(quiet && !st.Done) {
				continue
			}
			if err := c.processTranscript(ctx, t, idx, backfill, false); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// processTranscript reads a transcript from its stored cursor, writes its rows and spans, and stores the new
// state. final marks that the session is over, even before it is quiet. The caller holds c.mu.
func (c *Capture) processTranscript(ctx context.Context, t agentwire.Transcript, idx ledgerIndex, backfill, final bool) error {
	key := transcriptStateKey(t)
	st := c.state.Transcripts[key]
	quiet := !t.ModTime.IsZero() && c.o.Clock().Sub(t.ModTime) >= quietFor
	isFinal := quiet || final
	read, err := agentwire.ReadTranscript(ctx, t, st.Cursor, agentwire.TranscriptOptions{Final: isFinal, Text: true})
	if err != nil {
		return fmt.Errorf("read %s: %w", t.Path, err)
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
	newKey := key
	if next.Session != "" {
		newKey = origin(t.Harness) + ":" + next.Session
	}
	root := c.rootOf(next)
	lastPrompt := ""
	for _, ev := range read.Events {
		if ev.Type == agentwire.EventUser {
			lastPrompt = ev.Text
		}
	}
	c.link(t, next.Info, lastPrompt)
	if t.Harness != agentwire.Claude && c.skipVisor(ctx, root) {
		c.storeTranscriptState(key, newKey, next)
		c.dirty = true
		c.saveLocked(false)
		return nil
	}
	if err := c.appendRows(ctx, c.transcriptRows(t, next, read.Events, idx, backfill)); err != nil {
		return fmt.Errorf("write usage of %s: %w", t.Path, err)
	}
	spans := c.transcriptSpans(t, next, read.Events, idx)
	if err := c.appendSpans(ctx, spans); err != nil {
		return fmt.Errorf("write spans of %s: %w", t.Path, err)
	}
	refused := map[string]bool{}
	for _, ev := range read.Events {
		if ev.Type != agentwire.EventTool || ev.Tool == nil {
			continue
		}
		if ev.Refused || (t.Harness != agentwire.Claude && ev.Tool.Status == "failed") {
			refused[transcriptEventSpanID(t, next, ev)] = true
		}
	}
	c.adoptHeld(ctx, closedToolEvents(spans, refused))
	c.storeTranscriptState(key, newKey, next)
	c.dirty = true
	c.saveLocked(false)
	return nil
}

func (c *Capture) storeTranscriptState(oldKey, newKey string, st transcriptState) {
	if c.state.Transcripts == nil {
		c.state.Transcripts = map[string]transcriptState{}
	}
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
func (c *Capture) link(t agentwire.Transcript, info agentwire.TranscriptInfo, lastPrompt string) (wire.DaemonSession, bool) {
	if c.o.Sessions == nil || !isLinkHarness(string(t.Harness)) {
		return wire.DaemonSession{}, false
	}
	id := cmp.Or(info.ID, transcriptSessionID(t))
	if id == "" || info.Parent != "" || info.Root != "" && info.Root != id {
		return wire.DaemonSession{}, false
	}
	linker, ok := c.o.Sessions.(SessionLinker)
	if !ok {
		return wire.DaemonSession{}, false
	}
	if isOpenCodeHarness(t.Harness) {
		if _, ok := linker.OrcaByHarness(id); ok {
			return wire.DaemonSession{}, false
		}
	} else if _, ok := c.o.Sessions.ByHarness(id); ok {
		return wire.DaemonSession{}, false
	}
	candidates := linker.Unlinked(string(t.Harness), info.Started, 2*time.Minute)
	var matched []wire.DaemonSession
	for _, s := range candidates {
		if linkFolderMatch(s.Cwd, info.Cwd) {
			matched = append(matched, s)
		}
	}
	if len(matched) > 1 {
		lastPrompt = wire.Clip(lastPrompt, wire.MaxSessionPrompt)
		var keep []wire.DaemonSession
		for _, s := range matched {
			if strings.HasPrefix(lastPrompt, s.Prompt) {
				keep = append(keep, s)
			}
		}
		matched = keep
	}
	if len(matched) != 1 {
		return wire.DaemonSession{}, false
	}
	s := matched[0]
	if s.ID == "" || !linker.SetHarnessSession(s.ID, id) {
		return wire.DaemonSession{}, false
	}
	s.HarnessSession = id
	return s, true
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
func (c *Capture) linkFor(ctx context.Context, s wire.DaemonSession) (string, bool) {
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
	c.mu.Lock()
	c.load()
	c.loadTools()
	idx := c.index()
	for _, t := range list {
		if ctx.Err() != nil {
			break
		}
		key := transcriptStateKey(t)
		st, ok := c.state.Transcripts[key]
		quiet := !t.ModTime.IsZero() && c.o.Clock().Sub(t.ModTime) >= quietFor
		if ok && !transcriptChanged(t, st) && !(quiet && !st.Done) {
			continue
		}
		if err := c.processTranscript(ctx, t, idx, false, false); err != nil {
			c.o.Log.Debug("usage: link transcript", "path", t.Path, "err", err)
		}
	}
	c.saveLocked(true)
	c.mu.Unlock()
	if c.o.Sessions == nil {
		return "", false
	}
	if cur, ok := c.o.Sessions.Get(s.ID); ok && cur.HarnessSession != "" {
		return cur.HarnessSession, true
	}
	return "", false
}

// linkForWithin runs linkFor with the fill budget. A late read gives no link.
func (c *Capture) linkForWithin(ctx context.Context, s wire.DaemonSession) (string, bool) {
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
		if s, ok := c.o.Sessions.ByHarness(harnessSession); ok && s.Runtime == wire.RuntimeOversire {
			return true
		}
	}
	if c.o.Store != nil {
		if _, n, err := c.o.Store.UsageSum(ctx, usage.UsageSumFilter{Session: harnessSession, Subagent: "*", Runtime: wire.RuntimeOversire}); err == nil && n > 0 {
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
		case wire.UsagePlan, wire.UsageSpecCheck, wire.UsageWork, wire.UsageReview:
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

func (c *Capture) transcriptBook(t agentwire.Transcript, root string) (wire.DaemonSession, bool, string) {
	var s wire.DaemonSession
	var inBook bool
	if c.o.Sessions != nil {
		s, inBook = c.o.Sessions.ByHarness(root)
	}
	harness := string(t.Harness)
	if inBook && s.Harness != "" {
		harness = s.Harness
	}
	return s, inBook, harness
}

// transcriptTie gives the item, the tie and the ledger record of a transcript event.
func (c *Capture) transcriptTie(t agentwire.Transcript, st transcriptState, root string, s wire.DaemonSession, inBook bool,
	recs []session.TicketSession, at time.Time) (string, wire.SpanTie, *session.TicketSession) {
	in := tieInput{At: at, Cwd: st.Info.Cwd, Branch: st.Info.Branch, Task: st.Info.Task, Session: s, InBook: inBook, Recs: recs,
		PromptKeys: st.PromptKeys, EditKeys: st.EditKeys}
	if sub := st.Info.ID != "" && st.Info.ID != root; sub {
		if rootSt, ok := c.state.Transcripts[origin(t.Harness)+":"+root]; ok {
			p := tieInput{At: at, Cwd: rootSt.Info.Cwd, Branch: rootSt.Info.Branch, Session: s, InBook: inBook, Recs: recs,
				PromptKeys: rootSt.PromptKeys, EditKeys: rootSt.EditKeys}
			in.Parent, _, _ = c.itemTie(p)
		}
	}
	return c.itemTie(in)
}

// transcriptRows gives one row for each model call of the events. An aside call gives a row too.
func (c *Capture) transcriptRows(t agentwire.Transcript, st transcriptState, evs []agentwire.TranscriptEvent, idx ledgerIndex, backfill bool) []wire.TokenUsage {
	root := c.rootOf(st)
	sub := ""
	if st.Info.ID != "" && st.Info.ID != root {
		sub = st.Info.ID
	}
	s, inBook, harness := c.transcriptBook(t, root)
	recs := idx[root]
	delegates := t.Harness == agentwire.Claude && sub == "" && claudeDelegates(t.Path)
	var login string
	var loginDone bool
	var out []wire.TokenUsage
	for _, ev := range evs {
		if ev.Type != agentwire.EventUsage || ev.Usage == nil || ev.At.IsZero() {
			continue
		}
		u := ev.Usage
		id := origin(t.Harness) + ":" + cmp.Or(u.MessageID, ev.ID)
		row := wire.TokenUsage{ID: id, At: ev.At, Machine: c.o.Machine, Harness: harness,
			Model: cmp.Or(u.Model, st.Info.Model, "unknown"), Session: root,
			Tokens: countsOf(u.Input, u.Output, u.CacheRead, u.CacheCreation, u.CacheCreation5m, u.CacheCreation1h, u.Reasoning)}
		if sub != "" {
			row.Subagent, row.SubagentType, row.SubagentTask = sub, st.Info.AgentType, st.Info.Task
		}
		if inBook {
			row.Runtime, row.Agent, row.ObservedAccount = s.Runtime, s.Profile, s.Account
		}
		if row.ObservedAccount == "" && !backfill && c.o.Logins != nil {
			if !loginDone {
				login, _ = c.o.Logins.LoginAccount(harness, wire.OriginHomeUser)
				loginDone = true
			}
			row.ObservedAccount = login
		}
		var item string
		var tie wire.SpanTie
		var rec *session.TicketSession
		if t.Harness == agentwire.Claude {
			item, tie, rec = c.item(messagePoint{At: ev.At, Cwd: st.Info.Cwd, Branch: st.Info.Branch}, s, inBook, st.Info.Task, recs)
		} else {
			item, tie, rec = c.transcriptTie(t, st, root, s, inBook, recs, ev.At)
		}
		row.Item, row.Tie = item, tie
		role := ""
		switch {
		case rec != nil:
			role = rec.Role
		case inBook:
			role = keyRole(s.Key)
		}
		row.Role = role
		row.Phase = Classify(PhaseInput{Subagent: sub != "", AgentType: st.Info.AgentType, Task: st.Info.Task, Role: role, Delegates: delegates})
		row.Repo = repoOf(st.Info.Cwd)
		out = append(out, row)
	}
	return out
}

// transcriptSpans gives the model and tool spans of the events. An aside call gives no span.
func (c *Capture) transcriptSpans(t agentwire.Transcript, st transcriptState, evs []agentwire.TranscriptEvent, idx ledgerIndex) []wire.AgentSpan {
	root := c.rootOf(st)
	sub := ""
	if st.Info.ID != "" && st.Info.ID != root {
		sub = st.Info.ID
	}
	s, inBook, harness := c.transcriptBook(t, root)
	recs := idx[root]
	delegates := t.Harness == agentwire.Claude && sub == "" && claudeDelegates(t.Path)
	var waits map[string]string
	var out []wire.AgentSpan
	var prevEnd time.Time
	for _, ev := range evs {
		var r wire.AgentSpan
		switch ev.Type {
		case agentwire.EventUsage:
			if ev.Usage == nil || ev.Aside || ev.At.IsZero() {
				break
			}
			start := ev.Start
			if start.IsZero() {
				start = prevEnd
			}
			if start.IsZero() || start.After(ev.At) {
				start = ev.At
			}
			r = wire.AgentSpan{ID: transcriptEventSpanID(t, st, ev), Start: start, End: ev.At, Kind: wire.SpanModel, Sub: "response",
				Model: cmp.Or(ev.Usage.Model, st.Info.Model), OutputTokens: ev.Usage.Output, Turn: ev.Turn}
		case agentwire.EventTool:
			if ev.Tool == nil || ev.At.IsZero() {
				break
			}
			kind, spanSub, name := c.tools.Event(harness, st.Info.Cwd, *ev.Tool, ev.SubAgent)
			if t.Harness == agentwire.Claude && strings.HasPrefix(ev.ID, "wait:") && !ev.SubAgent {
				kind, spanSub = wire.SpanMachine, "background"
			}
			start := ev.Start
			if start.IsZero() || start.After(ev.At) {
				start = ev.At
			}
			r = wire.AgentSpan{ID: transcriptEventSpanID(t, st, ev), Start: start, End: ev.At, Kind: kind, Sub: spanSub,
				Name: name, Turn: ev.Turn}
			if kind == wire.SpanSubagent {
				if t.Harness == agentwire.Claude {
					if waits == nil {
						waits = claudeWaits(t.Path, sub != "")
					}
					r.WaitsOn = waits[ev.Tool.ID]
				} else if len(ev.SubSessions) == 1 {
					r.WaitsOn = ev.SubSessions[0]
				}
			}
		default:
			if !ev.At.IsZero() {
				prevEnd = ev.At
			}
			continue
		}
		if r.ID == "" || r.End.IsZero() {
			if !ev.At.IsZero() {
				prevEnd = ev.At
			}
			continue
		}
		r.Machine, r.Harness, r.Session, r.Source = c.o.Machine, harness, root, wire.SpanTranscript
		if sub != "" {
			r.Subagent, r.SubagentType = sub, st.Info.AgentType
		}
		if inBook {
			r.Runtime, r.Agent = s.Runtime, s.Profile
		}
		item, tie, rec := c.transcriptTie(t, st, root, s, inBook, recs, r.Start)
		r.Item, r.Tie = item, tie
		role := ""
		switch {
		case rec != nil:
			role = rec.Role
		case inBook:
			role = keyRole(s.Key)
		}
		r.Phase = Classify(PhaseInput{Subagent: sub != "", AgentType: st.Info.AgentType, Task: st.Info.Task, Role: role, Delegates: delegates})
		r.Repo = repoOf(st.Info.Cwd)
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
	c.load()
	c.loadTools()
	idx := c.index()
	var errs []error
	if err := c.processTranscript(ctx, t, idx, false, final == "" || final == "*"); err != nil {
		errs = append(errs, err)
	}
	root := harnessSession
	if st, ok := c.state.Transcripts[origin(t.Harness)+":"+transcriptSessionID(t)]; ok {
		root = c.rootOf(st)
	}
	type subTranscript struct {
		h  agentwire.Harness
		t  agentwire.Transcript
		id string
	}
	var subs []subTranscript
	seenSub := map[string]bool{}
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
		seenSub[st.Session] = true
		subs = append(subs, subTranscript{h: subH, t: subT, id: st.Session})
	}
	if t.Harness == agentwire.Claude {
		dir := filepath.Join(strings.TrimSuffix(t.Path, ".jsonl"), "subagents")
		paths, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
		for _, p := range paths {
			subT, err := agentwire.TranscriptAt(agentwire.Claude, p)
			if err != nil || subT.ID == "" || seenSub[subT.ID] {
				continue
			}
			seenSub[subT.ID] = true
			subs = append(subs, subTranscript{h: agentwire.Claude, t: subT, id: subT.ID})
		}
	}
	if final != "" && final != "*" && final != harnessSession {
		found := false
		for _, sub := range subs {
			if sub.id == final {
				found = true
				break
			}
		}
		if !found {
			if subT, err := agentwire.FindTranscript(h, home, final); err == nil {
				subs = append(subs, subTranscript{h: subT.Harness, t: subT, id: final})
			} else if !errors.Is(err, agentwire.ErrNoTranscript) {
				errs = append(errs, fmt.Errorf("usage sync: %w", err))
			}
		}
	}
	for _, sub := range subs {
		force := final == "*" || final == sub.id
		if err := c.processTranscript(ctx, sub.t, idx, false, force); err != nil {
			errs = append(errs, err)
		}
	}
	c.saveLocked(true)
	return errors.Join(errs...)
}
