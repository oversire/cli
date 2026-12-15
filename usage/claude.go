// Package usage reads the Claude Code transcripts and writes one usage row for each model message.
package usage

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/digest"
	"github.com/oversire/cli/spankind"
	"github.com/oversire/cli/wire"
)

// ClaudeFile is one transcript. Agent is the subagent id, or "" for a main session.
type ClaudeFile struct {
	Path, Project, Session, Agent string
	Size                          int64
	ModTime                       time.Time
}

// ClaudeFiles lists the main and subagent transcripts under projects that changed after since, oldest first.
// A missing projects folder gives no files.
func ClaudeFiles(projects string, since time.Time) ([]ClaudeFile, error) {
	var out []ClaudeFile
	add := func(path, project, session, agent string) {
		st, err := os.Stat(path)
		if err != nil || !st.Mode().IsRegular() || !st.ModTime().After(since) {
			return
		}
		out = append(out, ClaudeFile{Path: path, Project: project, Session: session, Agent: agent, Size: st.Size(), ModTime: st.ModTime()})
	}
	mains, err := filepath.Glob(filepath.Join(projects, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, p := range mains {
		add(p, filepath.Base(filepath.Dir(p)), strings.TrimSuffix(filepath.Base(p), ".jsonl"), "")
	}
	subs, err := filepath.Glob(filepath.Join(projects, "*", "*", "subagents", "agent-*.jsonl"))
	if err != nil {
		return nil, err
	}
	for _, p := range subs {
		dir := filepath.Dir(filepath.Dir(p))
		agent := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "agent-"), ".jsonl")
		add(p, filepath.Base(filepath.Dir(dir)), filepath.Base(dir), agent)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ModTime.Before(out[j].ModTime) })
	return out, nil
}

// ClaudeMessage is one model message with its final counts.
type ClaudeMessage struct {
	ID, Model, Session, Agent, Cwd, Branch string
	Sidechain                              bool
	At                                     time.Time
	Tokens                                 wire.TokenCounts
}

type claudeLine struct {
	Type         string     `json:"type"`
	SessionID    string     `json:"sessionId"`
	AgentID      string     `json:"agentId"`
	Cwd          string     `json:"cwd"`
	GitBranch    string     `json:"gitBranch"`
	RequestID    string     `json:"requestId"`
	Timestamp    string     `json:"timestamp"`
	IsSidechain  bool       `json:"isSidechain"`
	UUID         string     `json:"uuid"`
	TurnOrigin   string     `json:"turnOrigin"`
	IsMeta       bool       `json:"isMeta"`
	IsCompact    bool       `json:"isCompactSummary"`
	IsTranscript bool       `json:"isVisibleInTranscriptOnly"`
	Rejected     rejectMark `json:"toolUseResult"`
	Message      struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
			Creation      *struct {
				M5 int64 `json:"ephemeral_5m_input_tokens"`
				H1 int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
			Details *struct {
				Thinking int64 `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	} `json:"message"`
}

func (l claudeLine) message() (ClaudeMessage, bool) {
	u := l.Message.Usage
	id := l.Message.ID
	if id == "" {
		id = l.RequestID
	}
	if l.Type != "assistant" || u == nil || id == "" || l.Message.Model == "" || l.Message.Model == "<synthetic>" {
		return ClaudeMessage{}, false
	}
	t := wire.TokenCounts{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead}
	if u.Creation != nil {
		t.CacheWrite5m, t.CacheWrite1h = u.Creation.M5, u.Creation.H1
	} else {
		t.CacheWrite5m = u.CacheCreation
	}
	if u.Details != nil {
		t.Reasoning = u.Details.Thinking
	}
	at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
	return ClaudeMessage{ID: id, Model: l.Message.Model, Session: l.SessionID, Agent: l.AgentID, Cwd: l.Cwd, Branch: l.GitBranch,
		Sidechain: l.IsSidechain, At: at, Tokens: t}, true
}

// ReadClaude reads JSONL from the start of r and gives each message once, with the counts of its last line.
// With final false it holds back the last message, and used is the offset of its first line, so the next read
// starts there. It also holds back a last line with no newline. With final true it gives all messages and used is the end.
// A bad line is skipped.
func ReadClaude(r io.Reader, final bool) (msgs []ClaudeMessage, used int64, err error) {
	res, err := ReadClaudeAll(r, final, SpanCarry{}, nil)
	if err != nil {
		return nil, 0, err
	}
	return res.Msgs, res.Used, nil
}

// ClaudeRead is the result of one read of a transcript.
type ClaudeRead struct {
	Msgs  []ClaudeMessage
	Spans []ClaudeSpan
	Used  int64
	// Carry is the span state at Used. Give it to the next read.
	Carry SpanCarry
}

// ReadClaudeAll reads the usage messages and the spans of a transcript in one pass. The usage part has the rules
// of ReadClaude. carry is the span state at the start of r. A span that closes after Used comes again in the next
// read, with the same id. classify can be nil: then all MCP servers are local.
func ReadClaudeAll(r io.Reader, final bool, carry SpanCarry, classify spankind.Classifier) (ClaudeRead, error) {
	if classify == nil {
		classify = spankind.Tools{}
	}
	sr := spanReader{c: carry.clone(), classify: classify}
	br := bufio.NewReaderSize(r, 64*1024)
	var out ClaudeRead
	var off, holdFrom int64
	var curID string
	var held SpanCarry
	index := map[string]int{}
	for {
		line, rerr := br.ReadBytes('\n')
		start := off
		off += int64(len(line))
		complete := bytes.HasSuffix(line, []byte{'\n'})
		if len(line) > 0 && !complete && !final {
			off = start
			break
		}
		var l claudeLine
		if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &l) == nil {
			if m, ok := l.message(); ok {
				if m.ID != curID {
					curID, holdFrom = m.ID, start
					held = sr.c.clone()
				}
				if i, seen := index[m.ID]; seen {
					out.Msgs[i] = m
				} else {
					index[m.ID] = len(out.Msgs)
					out.Msgs = append(out.Msgs, m)
				}
			}
			sr.line(&l)
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return ClaudeRead{}, rerr
			}
			break
		}
	}
	if final {
		sr.closeMsg()
	}
	out.Spans = sr.spans
	if final || curID == "" {
		out.Used, out.Carry = off, sr.c
		return out, nil
	}
	i := index[curID]
	out.Msgs = append(out.Msgs[:i], out.Msgs[i+1:]...)
	out.Used, out.Carry = holdFrom, held
	return out, nil
}

// SubagentMeta is the content of agent-<id>.meta.json.
type SubagentMeta struct {
	AgentType   string `json:"agentType"`
	Description string `json:"description"`
	ToolUseID   string `json:"toolUseId"`
	Model       string `json:"model"`
	SpawnDepth  int    `json:"spawnDepth"`
}

// ReadSubagentMeta reads the meta file next to a subagent transcript. It gives fs.ErrNotExist when there is none.
func ReadSubagentMeta(jsonlPath string) (SubagentMeta, error) {
	var m SubagentMeta
	b, err := os.ReadFile(strings.TrimSuffix(jsonlPath, ".jsonl") + ".meta.json")
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return SubagentMeta{}, err
	}
	return m, nil
}

// ClaudeSpan is one span of a transcript. ToolUseID is the id of the tool call of a tool or wait span.
type ClaudeSpan struct {
	ID, Sub, Name, Model, Cwd, Branch, ToolUseID, WaitsOn string
	Kind                                                  wire.SpanKind
	Start, End                                            time.Time
	Turn                                                  int
	OutputTokens                                          int64
	// Refused is true when the user refused the tool call. The span ends at the refusal.
	Refused bool
}

// SpanCarry is the span state of a transcript between two reads. It is kept in the state file and holds no text.
type SpanCarry struct {
	// Subagent is true for a subagent transcript. A main transcript skips the sidechain entries.
	Subagent bool `json:"subagent,omitempty"`
	// Boundary is the time of the last prompt, tool result or task notification: the start of the next model span.
	Boundary time.Time `json:"boundary,omitzero"`
	// TurnEnd is the time of the last model entry when no tool is open. A prompt clears it.
	TurnEnd time.Time `json:"turnEnd,omitzero"`
	Msg     *openMsg  `json:"msg,omitempty"`
	// LastMsg is the id of the last closed message. A late entry of that message opens no new span.
	LastMsg    string              `json:"lastMsg,omitempty"`
	Tools      map[string]openTool `json:"tools,omitempty"`
	Background map[string]bgTask   `json:"background,omitempty"`
	Turn       int                 `json:"turn,omitempty"`
	Prompted   bool                `json:"prompted,omitempty"`
	PromptKeys []string            `json:"promptKeys,omitempty"`
	EditKeys   []string            `json:"editKeys,omitempty"`
	// Cwd and Branch are the last ones of the file.
	Cwd    string `json:"cwd,omitempty"`
	Branch string `json:"branch,omitempty"`
}

type openMsg struct {
	ID     string    `json:"id"`
	Start  time.Time `json:"start"`
	Last   time.Time `json:"last"`
	Model  string    `json:"model,omitempty"`
	Output int64     `json:"output,omitempty"`
	Turn   int       `json:"turn,omitempty"`
	Cwd    string    `json:"cwd,omitempty"`
	Branch string    `json:"branch,omitempty"`
}

type openTool struct {
	Start  time.Time     `json:"start"`
	Kind   wire.SpanKind `json:"kind"`
	Sub    string        `json:"sub,omitempty"`
	Name   string        `json:"name,omitempty"`
	Turn   int           `json:"turn,omitempty"`
	Cwd    string        `json:"cwd,omitempty"`
	Branch string        `json:"branch,omitempty"`
}

// bgTask is a call that runs in the background: a shell with run_in_background, or a subagent.
type bgTask struct {
	Kind wire.SpanKind `json:"kind"`
	Sub  string        `json:"sub,omitempty"`
	Name string        `json:"name,omitempty"`
	At   time.Time     `json:"at"`
}

// maxBackground limits the background calls that a carry keeps. The oldest goes first.
const maxBackground = 256

func (c SpanCarry) clone() SpanCarry {
	if c.Msg != nil {
		m := *c.Msg
		c.Msg = &m
	}
	c.Tools = maps.Clone(c.Tools)
	c.Background = maps.Clone(c.Background)
	c.PromptKeys = slices.Clone(c.PromptKeys)
	c.EditKeys = slices.Clone(c.EditKeys)
	return c
}

// rejectMark is true when toolUseResult is the refusal of the user.
type rejectMark bool

func (m *rejectMark) UnmarshalJSON(b []byte) error {
	*m = rejectMark(bytes.Equal(b, []byte(`"User rejected tool use"`)))
	return nil
}

type claudeBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Text      string          `json:"text"`
	ToolUseID string          `json:"tool_use_id"`
	Input     json.RawMessage `json:"input"`
}

type toolInput struct {
	RunInBackground bool   `json:"run_in_background"`
	FilePath        string `json:"file_path"`
	NotebookPath    string `json:"notebook_path"`
}

// notPrompt are the starts of user text that the harness adds.
var notPrompt = []string{"<task-notification>", "[Request interrupted by user", "<command-name>", "<local-command-stdout>",
	"<bash-input>", "<bash-stdout>"}

var (
	notifyToolUse = regexp.MustCompile(`<tool-use-id>\s*([^<\s]+)\s*</tool-use-id>`)
	editKey       = regexp.MustCompile(`/\.wt/([A-Za-z][A-Za-z0-9_]*-\d+)/`)
)

type spanReader struct {
	c        SpanCarry
	classify spankind.Classifier
	spans    []ClaudeSpan
}

func (r *spanReader) line(l *claudeLine) {
	if l.IsSidechain && !r.c.Subagent || l.Type != "assistant" && l.Type != "user" {
		return
	}
	at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return
	}
	if l.Cwd != "" {
		r.c.Cwd, r.c.Branch = l.Cwd, l.GitBranch
	}
	var text string
	var blocks []claudeBlock
	if c := bytes.TrimSpace(l.Message.Content); len(c) > 0 && c[0] == '"' {
		_ = json.Unmarshal(c, &text)
	} else if len(c) > 0 {
		_ = json.Unmarshal(c, &blocks)
	}
	if l.Type == "assistant" {
		r.assistant(l, at, blocks)
		return
	}
	var results, content bool
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			results = true
			r.result(b.ToolUseID, at, bool(l.Rejected))
		case "text":
			text += b.Text
			content = true
		case "image", "document":
			content = true
		}
	}
	if results {
		r.closeMsg()
		r.c.Boundary, r.c.TurnEnd = at, time.Time{}
		return
	}
	content = content || text != ""
	head := strings.TrimSpace(text)
	switch {
	case l.TurnOrigin == "task_notification" && !l.IsCompact && !l.IsTranscript,
		l.TurnOrigin == "" && strings.HasPrefix(head, "<task-notification>"):
		r.notification(l, at, text)
	case r.prompt(l, head, content):
		r.closeMsg()
		r.c.Turn++
		r.c.Boundary, r.c.TurnEnd = at, time.Time{}
		if r.c.Subagent && !r.c.Prompted {
			r.c.PromptKeys = uniqueKeys(text)
		}
		r.c.Prompted = true
	default:
		// A note of the harness (a resume after a limit, a scheduled wake-up) can start a model answer.
		if at.After(r.c.Boundary) {
			r.c.Boundary = at
		}
	}
}

// prompt tells if a user entry with no tool result is a real prompt.
func (r *spanReader) prompt(l *claudeLine, head string, content bool) bool {
	if l.IsMeta || l.IsCompact || l.IsTranscript {
		return false
	}
	if l.TurnOrigin != "" {
		return true
	}
	if !content {
		return false
	}
	for _, p := range notPrompt {
		if strings.HasPrefix(head, p) {
			return false
		}
	}
	return true
}

// notification closes the wait on a background call when the agent was idle at the end of a turn.
func (r *spanReader) notification(l *claudeLine, at time.Time, text string) {
	if !r.c.TurnEnd.IsZero() && at.After(r.c.TurnEnd) {
		if m := notifyToolUse.FindStringSubmatch(text); m != nil {
			if bg, ok := r.c.Background[m[1]]; ok {
				id := l.UUID
				if id == "" {
					id = fmt.Sprintf("%s.%d", m[1], at.UnixMilli())
				}
				r.spans = append(r.spans, ClaudeSpan{ID: "claude:wait:" + id, Kind: bg.Kind, Sub: bg.Sub, Name: bg.Name,
					ToolUseID: m[1], Start: r.c.TurnEnd, End: at, Turn: r.c.Turn, Cwd: r.c.Cwd, Branch: r.c.Branch})
			}
		}
	}
	r.closeMsg()
	r.c.Boundary, r.c.TurnEnd = at, time.Time{}
}

func (r *spanReader) assistant(l *claudeLine, at time.Time, blocks []claudeBlock) {
	id := cmp.Or(l.Message.ID, l.RequestID)
	if id == "" || l.Message.Model == "<synthetic>" {
		return
	}
	if r.c.Msg != nil && r.c.Msg.ID != id {
		r.closeMsg()
	}
	if r.c.Msg == nil && id != r.c.LastMsg {
		start := r.c.Boundary
		if start.IsZero() || start.After(at) {
			start = at
		}
		r.c.Msg = &openMsg{ID: id, Start: start, Model: l.Message.Model, Turn: r.c.Turn, Cwd: l.Cwd, Branch: l.GitBranch}
	}
	if m := r.c.Msg; m != nil {
		m.Last = at
		if u := l.Message.Usage; u != nil {
			m.Output = u.Output
		}
	}
	var tools bool
	for _, b := range blocks {
		if b.Type != "tool_use" || b.ID == "" {
			continue
		}
		tools = true
		r.openTool(b, at, l)
	}
	switch {
	case tools:
		r.c.TurnEnd = time.Time{}
	case len(r.c.Tools) == 0:
		r.c.TurnEnd = at
	}
}

func (r *spanReader) openTool(b claudeBlock, at time.Time, l *claudeLine) {
	kind, sub, name := r.classify.Tool(digest.Claude, l.Cwd, b.Name, b.Input)
	if r.c.Tools == nil {
		r.c.Tools = map[string]openTool{}
	}
	r.c.Tools[b.ID] = openTool{Start: at, Kind: kind, Sub: sub, Name: name, Turn: r.c.Turn, Cwd: l.Cwd, Branch: l.GitBranch}
	var in toolInput
	edit := agentwire.ClassifyTool(b.Name) == agentwire.ToolEdit
	if b.Name == "Bash" || edit {
		_ = json.Unmarshal(b.Input, &in)
	}
	switch {
	case kind == wire.SpanSubagent:
		r.background(b.ID, bgTask{Kind: wire.SpanSubagent, Name: name, At: at})
	case b.Name == "Bash" && in.RunInBackground:
		r.background(b.ID, bgTask{Kind: wire.SpanMachine, Sub: "background", Name: name, At: at})
	case edit:
		for _, p := range []string{in.FilePath, in.NotebookPath} {
			if m := editKey.FindStringSubmatch(filepath.ToSlash(p)); m != nil {
				if k := strings.ToUpper(m[1]); !contains(r.c.EditKeys, k) {
					r.c.EditKeys = append(r.c.EditKeys, k)
				}
			}
		}
	}
}

func (r *spanReader) background(id string, t bgTask) {
	if r.c.Background == nil {
		r.c.Background = map[string]bgTask{}
	}
	if len(r.c.Background) >= maxBackground {
		var old string
		for k, v := range r.c.Background {
			if old == "" || v.At.Before(r.c.Background[old].At) {
				old = k
			}
		}
		delete(r.c.Background, old)
	}
	r.c.Background[id] = t
}

func (r *spanReader) result(id string, at time.Time, refused bool) {
	t, ok := r.c.Tools[id]
	if !ok {
		return
	}
	delete(r.c.Tools, id)
	end := at
	if end.Before(t.Start) {
		end = t.Start
	}
	r.spans = append(r.spans, ClaudeSpan{ID: "claude:" + id, Kind: t.Kind, Sub: t.Sub, Name: t.Name, ToolUseID: id,
		Start: t.Start, End: end, Turn: t.Turn, Cwd: t.Cwd, Branch: t.Branch, Refused: refused})
}

func (r *spanReader) closeMsg() {
	m := r.c.Msg
	if m == nil {
		return
	}
	r.c.Msg, r.c.LastMsg = nil, m.ID
	if m.Last.After(r.c.Boundary) {
		r.c.Boundary = m.Last
	}
	// The entries of a message are not always in time order.
	end := m.Last
	if end.Before(m.Start) {
		end = m.Start
	}
	r.spans = append(r.spans, ClaudeSpan{ID: "claude:" + m.ID, Kind: wire.SpanModel, Sub: "response", Model: m.Model,
		Start: m.Start, End: end, Turn: m.Turn, OutputTokens: m.Output, Cwd: m.Cwd, Branch: m.Branch})
}
