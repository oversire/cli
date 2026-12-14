package usage

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "claude", "main.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ids(msgs []ClaudeMessage) string {
	var s []string
	for _, m := range msgs {
		s = append(s, m.ID)
	}
	return strings.Join(s, ",")
}

func TestReadClaudeDedupesByMessageID(t *testing.T) {
	msgs, used, err := ReadClaude(bytes.NewReader(fixture(t)), true)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(msgs); got != "msg_1,msg_2,msg_3,msg_4" {
		t.Fatal(got)
	}
	if used != int64(len(fixture(t))) {
		t.Fatal(used)
	}
	if msgs[0].Tokens.Output != 50 || msgs[1].Tokens.Output != 80 || msgs[3].Tokens.Output != 9 {
		t.Fatalf("the counts are not from the last line: %+v", msgs)
	}
	if m := msgs[0]; m.Session != "11111111-aaaa-4bbb-8ccc-000000000001" || m.Cwd != "/work/app" || m.Model != "claude-opus-4-7" || m.At.IsZero() {
		t.Fatalf("%+v", m)
	}
}

func TestReadClaudeHoldsLastMessage(t *testing.T) {
	data := fixture(t)
	msgs, used, err := ReadClaude(bytes.NewReader(data), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(msgs); got != "msg_1,msg_2,msg_3" {
		t.Fatal(got)
	}
	if !strings.HasPrefix(string(data[used:]), `{"type": "assistant"`) || !strings.Contains(string(data[used:]), "msg_4") {
		t.Fatalf("used %d does not start the last message: %q", used, data[used:min(int(used)+80, len(data))])
	}
	rest, end, err := ReadClaude(bytes.NewReader(data[used:]), true)
	if err != nil || ids(rest) != "msg_4" || end != int64(len(data))-used {
		t.Fatal(ids(rest), end, err)
	}
}

func TestReadClaudeHoldsPartialLine(t *testing.T) {
	data := fixture(t)
	cut := data[:len(data)-20]
	_, used, err := ReadClaude(bytes.NewReader(cut), false)
	if err != nil || bytes.Contains(cut[used:], []byte("msg_3")) {
		t.Fatal(used, err)
	}
}

func TestReadClaudeCacheSplit(t *testing.T) {
	msgs, _, _ := ReadClaude(bytes.NewReader(fixture(t)), true)
	if c := msgs[0].Tokens; c.CacheWrite5m != 200 || c.CacheWrite1h != 50 || c.Reasoning != 20 || c.Input != 10 || c.CacheRead != 100 {
		t.Fatalf("split: %+v", c)
	}
	if c := msgs[2].Tokens; c.CacheWrite5m != 300 || c.CacheWrite1h != 0 {
		t.Fatalf("no cache_creation object: %+v", c)
	}
}

func TestReadClaudeSkipsBadLines(t *testing.T) {
	in := "{broken \"usage\"\n" + `{"type":"user","message":{"usage":{"input_tokens":5}}}` + "\n"
	msgs, used, err := ReadClaude(strings.NewReader(in), true)
	if err != nil || len(msgs) != 0 || used != int64(len(in)) {
		t.Fatal(msgs, used, err)
	}
}

func TestReadClaudeUsesRequestID(t *testing.T) {
	in := `{"type":"assistant","requestId":"req_9","timestamp":"2026-12-10T10:00:00Z","message":{"model":"m","usage":{"input_tokens":1}}}` + "\n"
	msgs, _, _ := ReadClaude(strings.NewReader(in), true)
	if len(msgs) != 1 || msgs[0].ID != "req_9" {
		t.Fatal(msgs)
	}
}

func TestReadSubagentMeta(t *testing.T) {
	dir := t.TempDir()
	meta, _ := os.ReadFile(filepath.Join("testdata", "claude", "agent-a1.meta.json"))
	os.WriteFile(filepath.Join(dir, "agent-a1.meta.json"), meta, 0o600)
	m, err := ReadSubagentMeta(filepath.Join(dir, "agent-a1.jsonl"))
	if err != nil || m.AgentType != "general-purpose" || m.Description != "Implement OVERSIRE-859 hook approver" || m.ToolUseID != "toolu_01ABC" || m.SpawnDepth != 1 {
		t.Fatal(m, err)
	}
	if _, err := ReadSubagentMeta(filepath.Join(dir, "agent-zz.jsonl")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestClaudeFilesSince(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	put := func(rel string, age time.Duration) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("{}\n"), 0o600)
		os.Chtimes(p, now.Add(-age), now.Add(-age))
	}
	put("-p/old.jsonl", 40*24*time.Hour)
	put("-p/new.jsonl", time.Hour)
	put("-p/new/subagents/agent-a1.jsonl", time.Minute)
	put("-p/new/subagents/agent-a1.meta.json", time.Minute)
	files, err := ClaudeFiles(root, now.Add(-30*24*time.Hour))
	if err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
	if f := files[0]; f.Session != "new" || f.Agent != "" || f.Project != "-p" {
		t.Fatalf("%+v", f)
	}
	if f := files[1]; f.Session != "new" || f.Agent != "a1" || f.Project != "-p" || f.Size != 3 {
		t.Fatalf("%+v", f)
	}
	if none, err := ClaudeFiles(filepath.Join(root, "missing"), now); err != nil || len(none) != 0 {
		t.Fatal(none, err)
	}
}
