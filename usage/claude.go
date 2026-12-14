// Package usage reads the Claude Code transcripts and writes one usage row for each model message.
package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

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
	Type        string `json:"type"`
	SessionID   string `json:"sessionId"`
	AgentID     string `json:"agentId"`
	Cwd         string `json:"cwd"`
	GitBranch   string `json:"gitBranch"`
	RequestID   string `json:"requestId"`
	Timestamp   string `json:"timestamp"`
	IsSidechain bool   `json:"isSidechain"`
	Message     struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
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

var usageMark = []byte(`"usage"`)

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
	br := bufio.NewReaderSize(r, 64*1024)
	var off, holdFrom int64
	var curID string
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
		if bytes.Contains(line, usageMark) {
			var l claudeLine
			if json.Unmarshal(line, &l) == nil {
				if m, ok := l.message(); ok {
					if m.ID != curID {
						curID, holdFrom = m.ID, start
					}
					if i, seen := index[m.ID]; seen {
						msgs[i] = m
					} else {
						index[m.ID] = len(msgs)
						msgs = append(msgs, m)
					}
				}
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return nil, 0, rerr
			}
			break
		}
	}
	if final {
		return msgs, off, nil
	}
	if curID == "" {
		return msgs, off, nil
	}
	i := index[curID]
	msgs = append(msgs[:i], msgs[i+1:]...)
	return msgs, holdFrom, nil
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
