package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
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

func readSpans(t *testing.T, name string, final bool, carry SpanCarry) ClaudeRead {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "spans", name))
	if err != nil {
		t.Fatal(err)
	}
	res, err := ReadClaudeAll(bytes.NewReader(b), final, carry, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func spanByID(t *testing.T, spans []ClaudeSpan, id string) ClaudeSpan {
	t.Helper()
	for _, s := range spans {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no span %s in %+v", id, spans)
	return ClaudeSpan{}
}

func ms(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, "2026-12-10T"+s+"Z")
	if err != nil {
		panic(err)
	}
	return t
}

func TestReadClaudeAllModelThenTool(t *testing.T) {
	res := readSpans(t, "model_tool.jsonl", true, SpanCarry{})
	if len(res.Spans) != 3 {
		t.Fatalf("%+v", res.Spans)
	}
	m := spanByID(t, res.Spans, "claude:msg_a")
	if m.Kind != wire.SpanModel || m.Sub != "response" || !m.Start.Equal(ms("17:38:05.874")) || !m.End.Equal(ms("17:38:09.118")) ||
		m.Model != "claude-opus-4-7" || m.OutputTokens != 7 || m.Turn != 1 {
		t.Fatalf("model span: %+v", m)
	}
	b := spanByID(t, res.Spans, "claude:toolu_1")
	if b.Kind != wire.SpanMachine || b.Sub != "test" || b.Name != "go test" || !b.Start.Equal(ms("17:38:09.118")) || !b.End.Equal(ms("17:38:10.416")) {
		t.Fatalf("tool span: %+v", b)
	}
	if e := spanByID(t, res.Spans, "claude:msg_b"); !e.Start.Equal(ms("17:38:10.416")) || !e.End.Equal(ms("17:38:12.345")) {
		t.Fatalf("the last answer starts at the result: %+v", e)
	}
}

func TestReadClaudeAllParallelTools(t *testing.T) {
	res := readSpans(t, "parallel.jsonl", true, SpanCarry{})
	r1, r2 := spanByID(t, res.Spans, "claude:toolu_r1"), spanByID(t, res.Spans, "claude:toolu_r2")
	if r1.Kind != wire.SpanTool || r1.Sub != "read" || !r1.End.Equal(ms("17:40:02.611")) || r2.Sub != "search" || !r2.Start.Equal(ms("17:40:02.507")) {
		t.Fatalf("%+v %+v", r1, r2)
	}
	if q := spanByID(t, res.Spans, "claude:msg_q"); !q.Start.Equal(ms("17:40:02.919")) {
		t.Fatalf("the next answer starts at the last result: %+v", q)
	}
}

func TestReadClaudeAllHoldsAnOpenTool(t *testing.T) {
	b, _ := os.ReadFile(filepath.Join("testdata", "spans", "model_tool.jsonl"))
	lines := bytes.SplitAfter(b, []byte("\n"))
	head := bytes.Join(lines[:3], nil)
	res, err := ReadClaudeAll(bytes.NewReader(head), false, SpanCarry{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Spans {
		if s.ID == "claude:toolu_1" {
			t.Fatal("an open tool gives a span")
		}
	}
	data, _ := json.Marshal(res.Carry)
	var carry SpanCarry
	if err := json.Unmarshal(data, &carry); err != nil {
		t.Fatal(err)
	}
	rest, err := ReadClaudeAll(bytes.NewReader(b[res.Used:]), true, carry, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := spanByID(t, rest.Spans, "claude:toolu_1"); !s.Start.Equal(ms("17:38:09.118")) || !s.End.Equal(ms("17:38:10.416")) {
		t.Fatalf("%+v", s)
	}
	if m := spanByID(t, rest.Spans, "claude:msg_a"); !m.Start.Equal(ms("17:38:05.874")) {
		t.Fatalf("the carry keeps the prompt time: %+v", m)
	}
}

// readClaudeOld is ReadClaude before the spans.
func readClaudeOld(r io.Reader, final bool) (msgs []ClaudeMessage, used int64) {
	br := bufio.NewReaderSize(r, 64*1024)
	var off, holdFrom int64
	var curID string
	index := map[string]int{}
	for {
		line, rerr := br.ReadBytes('\n')
		start := off
		off += int64(len(line))
		if len(line) > 0 && !bytes.HasSuffix(line, []byte{'\n'}) && !final {
			off = start
			break
		}
		if bytes.Contains(line, []byte(`"usage"`)) {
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
			break
		}
	}
	if final || curID == "" {
		return msgs, off
	}
	i := index[curID]
	return append(msgs[:i], msgs[i+1:]...), holdFrom
}

func TestReadClaudeAllKeepsTheUsage(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "*", "*.jsonl"))
	if len(files) < 5 {
		t.Fatal(files)
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, data := range [][]byte{b, b[:len(b)-15]} {
			for _, final := range []bool{false, true} {
				want, wantUsed := readClaudeOld(bytes.NewReader(data), final)
				got, err := ReadClaudeAll(bytes.NewReader(data), final, SpanCarry{}, nil)
				if err != nil || !reflect.DeepEqual(got.Msgs, want) || got.Used != wantUsed {
					t.Fatalf("%s final=%v: %v %d != %d %v", f, final, ids(got.Msgs), got.Used, wantUsed, err)
				}
			}
		}
	}
}

func userLine(at string, fields map[string]any, content any) string {
	m := map[string]any{"type": "user", "sessionId": "s-1", "timestamp": "2026-12-10T" + at + "Z", "message": map[string]any{"role": "user", "content": content}}
	maps.Copy(m, fields)
	b, _ := json.Marshal(m)
	return string(b) + "\n"
}

func TestReadClaudeAllPromptMarks(t *testing.T) {
	first := userLine("10:00:00.001", map[string]any{"turnOrigin": "human"}, "hi")
	text := func(s string) any { return []map[string]any{{"type": "text", "text": s}} }
	cases := []struct {
		name   string
		line   string
		prompt bool
	}{
		{"human", userLine("10:00:01.001", map[string]any{"turnOrigin": "human"}, "next"), true},
		{"sdk", userLine("10:00:01.001", map[string]any{"turnOrigin": "sdk"}, "next"), true},
		{"meta", userLine("10:00:01.001", map[string]any{"isMeta": true}, "x"), false},
		{"compact", userLine("10:00:01.001", map[string]any{"isCompactSummary": true}, "x"), false},
		{"transcript only", userLine("10:00:01.001", map[string]any{"isVisibleInTranscriptOnly": true}, "x"), false},
		{"human transcript only", userLine("10:00:01.001", map[string]any{"turnOrigin": "human", "isVisibleInTranscriptOnly": true}, "x"), false},
		{"command", userLine("10:00:01.001", nil, "<command-name>/clear</command-name>"), false},
		{"command out", userLine("10:00:01.001", nil, "<local-command-stdout>x</local-command-stdout>"), false},
		{"bash input", userLine("10:00:01.001", nil, "<bash-input>ls</bash-input>"), false},
		{"bash out", userLine("10:00:01.001", nil, "<bash-stdout>x</bash-stdout>"), false},
		{"interrupt", userLine("10:00:01.001", nil, text("[Request interrupted by user for tool use]")), false},
		{"notification", userLine("10:00:01.001", nil, "<task-notification>x</task-notification>"), false},
		{"task notification", userLine("10:00:01.001", map[string]any{"turnOrigin": "task_notification"}, "x"), false},
		{"auto continuation", userLine("10:00:01.001", map[string]any{"turnOrigin": "auto_continuation", "isMeta": true}, "x"), false},
		{"old prompt", userLine("10:00:01.001", nil, text("next")), true},
	}
	for _, c := range cases {
		res, err := ReadClaudeAll(strings.NewReader(first+c.line), true, SpanCarry{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if c.prompt {
			want = 2
		}
		if res.Carry.Turn != want {
			t.Errorf("%s: turn %d, want %d", c.name, res.Carry.Turn, want)
		}
	}
}

func TestReadClaudeAllRefusedTool(t *testing.T) {
	res := readSpans(t, "refused.jsonl", true, SpanCarry{})
	p := spanByID(t, res.Spans, "claude:toolu_p")
	if !p.Refused || p.Kind != wire.SpanRemote || p.Sub != "git" || p.Name != "git push" || !p.End.Equal(ms("18:00:09.009")) {
		t.Fatalf("%+v", p)
	}
	if res.Carry.Turn != 1 {
		t.Fatalf("the interrupt mark is a prompt: turn %d", res.Carry.Turn)
	}
}

func TestReadClaudeAllBackgroundWait(t *testing.T) {
	res := readSpans(t, "background.jsonl", true, SpanCarry{})
	var waits []ClaudeSpan
	for _, s := range res.Spans {
		if strings.HasPrefix(s.ID, "claude:wait:") {
			waits = append(waits, s)
		}
	}
	if len(waits) != 1 {
		t.Fatalf("a notification after a prompt gives no wait: %+v", waits)
	}
	w := waits[0]
	if w.ID != "claude:wait:n1" || w.Kind != wire.SpanMachine || w.Sub != "background" || w.Name != "sleep" || w.ToolUseID != "toolu_bg" ||
		!w.Start.Equal(ms("19:00:04.004")) || !w.End.Equal(ms("19:00:32.032")) {
		t.Fatalf("%+v", w)
	}
	if m := spanByID(t, res.Spans, "claude:msg_3"); !m.Start.Equal(ms("19:00:32.032")) {
		t.Fatalf("the next answer starts at the notification: %+v", m)
	}
	if res.Carry.Turn != 2 {
		t.Fatalf("a notification is not a prompt: turn %d", res.Carry.Turn)
	}
}

func TestReadClaudeAllBackgroundSubagent(t *testing.T) {
	res := readSpans(t, "background_agent.jsonl", true, SpanCarry{})
	w := spanByID(t, res.Spans, "claude:wait:n1")
	if w.Kind != wire.SpanSubagent || w.Name != "Agent" || w.ToolUseID != "toolu_bg" {
		t.Fatalf("%+v", w)
	}
	var split wire.AgentTimeSplit
	split.Add(w.Kind, w.End.Sub(w.Start).Milliseconds())
	if !split.IsZero() {
		t.Fatal("a wait on a subagent counts")
	}
	if c := spanByID(t, res.Spans, "claude:toolu_bg"); c.Kind != wire.SpanSubagent {
		t.Fatalf("%+v", c)
	}
}

func TestReadClaudeAllSubagentPromptKeys(t *testing.T) {
	res := readSpans(t, "subagent.jsonl", true, SpanCarry{Subagent: true})
	if !reflect.DeepEqual(res.Carry.PromptKeys, []string{"OVERSIRE-862"}) || !reflect.DeepEqual(res.Carry.EditKeys, []string{"OVERSIRE-862"}) {
		t.Fatalf("%+v", res.Carry)
	}
	if len(res.Spans) != 3 {
		t.Fatalf("a subagent file reads its sidechain entries: %+v", res.Spans)
	}
	main := readSpans(t, "subagent.jsonl", true, SpanCarry{})
	if len(main.Spans) != 0 || main.Carry.Turn != 0 {
		t.Fatalf("a main file skips the sidechain entries: %+v", main.Spans)
	}
	two := userLine("10:00:00.001", map[string]any{"isSidechain": true}, "Check OVERSIRE-1 and OVERSIRE-2")
	res2, _ := ReadClaudeAll(strings.NewReader(two), true, SpanCarry{Subagent: true}, nil)
	if !reflect.DeepEqual(res2.Carry.PromptKeys, []string{"OVERSIRE-1", "OVERSIRE-2"}) {
		t.Fatalf("%+v", res2.Carry.PromptKeys)
	}
}

// BenchmarkReadClaudeAll reads a 20 MB transcript. It shows the cost of the full decode.
func BenchmarkReadClaudeAll(b *testing.B) {
	unit, _ := os.ReadFile(filepath.Join("testdata", "spans", "model_tool.jsonl"))
	pad := `{"type":"attachment","timestamp":"2026-12-10T17:38:05.874Z","attachment":{"content":"` + strings.Repeat("x", 4000) + `"}}` + "\n"
	var buf bytes.Buffer
	for i := 0; buf.Len() < 20<<20; i++ {
		buf.Write(bytes.ReplaceAll(unit, []byte(`"msg_`), []byte(fmt.Sprintf(`"m%d_`, i))))
		buf.WriteString(pad)
	}
	data := buf.Bytes()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for b.Loop() {
		if _, err := ReadClaudeAll(bytes.NewReader(data), true, SpanCarry{}, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func TestReadClaudeAllHarnessNoteStartsTheAnswer(t *testing.T) {
	asst := func(at, id, model string) string {
		b, _ := json.Marshal(map[string]any{"type": "assistant", "sessionId": "s-1", "timestamp": "2026-12-10T" + at + "Z",
			"message": map[string]any{"id": id, "model": model, "content": []map[string]any{{"type": "text", "text": "x"}}}})
		return string(b) + "\n"
	}
	in := userLine("10:00:00.001", map[string]any{"turnOrigin": "human"}, "go") +
		asst("10:00:01.001", "syn", "<synthetic>") +
		userLine("12:30:00.001", map[string]any{"isMeta": true}, "resume") +
		asst("12:30:05.005", "msg_1", "claude-opus-4-7")
	res, _ := ReadClaudeAll(strings.NewReader(in), true, SpanCarry{}, nil)
	if len(res.Spans) != 1 || !res.Spans[0].Start.Equal(ms("12:30:00.001")) || res.Carry.Turn != 1 {
		t.Fatalf("%+v", res.Spans)
	}
}
