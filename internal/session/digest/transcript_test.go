package digest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	agentwire "github.com/trebi-ai/agent-wire"
)

func sameJSON(t *testing.T, name string, want []byte, got any) {
	t.Helper()
	out, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(want, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("%s: digest differs\nwant %s\ngot  %s", name, want, out)
	}
}

func TestCodexDigestFixtures(t *testing.T) {
	inputs, err := filepath.Glob(filepath.Join("testdata", "codex", "*.jsonl"))
	if err != nil || len(inputs) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	r := NewTranscriptReader(agentwire.Codex, t.TempDir())
	for _, in := range inputs {
		name := strings.TrimSuffix(filepath.Base(in), ".jsonl")
		want, err := os.ReadFile(strings.TrimSuffix(in, ".jsonl") + ".json")
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.Digest(in, nil, session.DigestFromFile)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sameJSON(t, name, want, got)
	}
}

func TestCodexDigestSkipsInjectedContext(t *testing.T) {
	path := filepath.Join("testdata", "codex", "basic.jsonl")
	tr, err := agentwire.TranscriptAt(agentwire.Codex, path)
	if err != nil {
		t.Fatal(err)
	}
	read, err := agentwire.ReadTranscript(context.Background(), tr, agentwire.TranscriptCursor{},
		agentwire.TranscriptOptions{Final: true, Text: true})
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	for _, ev := range read.Events {
		if ev.Type != agentwire.EventUser {
			continue
		}
		prompts = append(prompts, ev.Text)
		if strings.Contains(ev.Text, "developer instructions") || strings.Contains(ev.Text, "environment_context") {
			t.Fatalf("injected context became a prompt: %q", ev.Text)
		}
	}
	want := []string{
		"work on OVERSIRE-200: add a retry to the sync client",
		"also log each retry",
		"commit it",
	}
	if len(prompts) != len(want) {
		t.Fatalf("prompts = %q", prompts)
	}
	for i := range want {
		if prompts[i] != want[i] {
			t.Fatalf("prompt %d = %q, want %q", i, prompts[i], want[i])
		}
	}
	d := DigestEvents(Codex, read.Info.ID, read.Events, nil, session.DigestFromFile)
	if d.Turns != 3 || len(d.Last) != 3 || d.Last[0].Prompt != want[0] {
		t.Fatalf("digest: %+v", d)
	}
	// A notice prompt is skipped even when it reaches DigestEvents as a user event.
	d = DigestEvents(Codex, "s1", []agentwire.TranscriptEvent{
		{Event: agentwire.Event{Type: agentwire.EventUser, Text: "<environment_context>x</environment_context>"}},
		{Event: agentwire.Event{Type: agentwire.EventUser, Text: "real prompt"}},
		{Event: agentwire.Event{Type: agentwire.EventAssistant, Text: "real answer"}},
	}, nil, session.DigestFromFile)
	if d.Turns != 1 || d.Last[0].Prompt != "real prompt" || d.Last[0].Text != "real answer" {
		t.Fatalf("notice digest: %+v", d)
	}
}

func TestCodexDigestBudget(t *testing.T) {
	path := filepath.Join("testdata", "codex", "basic.jsonl")
	r := NewTranscriptReader(agentwire.Codex, t.TempDir())
	b := session.NewHistoryBudget(1, 1, 5)
	d, err := r.Digest(path, &b, session.DigestFromRunner)
	if err != nil {
		t.Fatal(err)
	}
	if d.Turns != 3 || len(d.Earlier) != 1 || len(d.Last) != 1 || !d.Truncated || d.Source != session.DigestFromRunner {
		t.Fatalf("budget digest: %+v", d)
	}
	if d.Earlier[0].Prompt != "also log each retry" || d.Earlier[0].Closing != "Each retry now writes one log line." {
		t.Fatalf("earlier: %+v", d.Earlier)
	}
	if d.Last[0].Prompt != "commit it" || d.Last[0].Tools != 1 || len([]rune(d.Last[0].Text)) != 5 {
		t.Fatalf("last: %+v", d.Last)
	}
	b = session.NewHistoryBudget(0, 0, 5)
	d, err = r.Digest(path, &b, session.DigestFromFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Earlier) != 0 || len(d.Last) != 0 || d.Earlier == nil || d.Last == nil || !d.Truncated {
		t.Fatalf("empty budget digest: %+v", d)
	}
}

func TestCodexFind(t *testing.T) {
	home := t.TempDir()
	id := "01a12345-6789-7abc-8def-0123456789ab"
	path := filepath.Join(home, ".codex", "sessions", "2026", "12", "17",
		"rollout-2026-12-17T10-00-00-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join("testdata", "codex", "basic.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := ForHarness(Codex, home)
	if err != nil {
		t.Fatal(err)
	}
	finder, ok := r.(interface{ Find(string) (string, error) })
	if !ok {
		t.Fatalf("reader has no Find: %T", r)
	}
	got, err := finder.Find(id)
	if err != nil || got != path {
		t.Fatalf("Find = %q, %v; want %q", got, err, path)
	}
	if _, err := finder.Find("01a12345-6789-7abc-8def-0123456789ff"); !errors.Is(err, ErrNoSession) ||
		!errors.Is(err, agentwire.ErrNoTranscript) {
		t.Fatalf("unknown id error = %v", err)
	}
}

func TestClaudeFixtures(t *testing.T) {
	inputs, err := filepath.Glob(filepath.Join("..", "..", "..", "contract", "fixtures", "session-digest", "claude", "*.jsonl"))
	if err != nil || len(inputs) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	r := NewTranscriptReader(agentwire.Claude, t.TempDir())
	for _, in := range inputs {
		name := strings.TrimSuffix(filepath.Base(in), ".jsonl")
		want, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "fixtures", "session-digest", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.Digest(in, nil, session.DigestFromFile)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sameJSON(t, name, want, got)
		var decoded session.SessionDigest
		if err := app.Decode(want, &decoded); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sameJSON(t, name+" round trip", want, decoded)
	}
}

func TestClaudeBudget(t *testing.T) {
	in := filepath.Join("..", "..", "..", "contract", "fixtures", "session-digest", "claude", "long.jsonl")
	r := NewTranscriptReader(agentwire.Claude, t.TempDir())
	b := session.NewHistoryBudget(0, 1, 5)
	d, err := r.Digest(in, &b, session.DigestFromRunner)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Earlier) != 0 || len(d.Last) != 1 || !d.Truncated || len([]rune(d.Last[0].Text)) > 5 || d.Source != "runner" {
		t.Fatalf("%+v", d)
	}
	b = session.NewHistoryBudget(0, 0, 5)
	if d, _ = r.Digest(in, &b, "file"); len(d.Last) != 0 || d.Earlier == nil || d.Last == nil {
		t.Fatalf("%+v", d)
	}
}

func TestClaudeLines(t *testing.T) {
	long := strings.Repeat("é", 3<<20) // a line of several MB
	lines := []string{
		`not json`,
		`null`,
		`[1,2]`,
		`{"type":"user","isSidechain":true,"message":{"content":"side"}}`,
		`{"type":"user","message":{"content":"  hello  "}}`,
		`{"type":"assistant","message":{"id":"m1","model":"m","content":[{"type":"text","text":"` + long + `"},{"type":"tool_use","id":"t1","name":"Bash","input":{}}]}}`,
		`{"type":"user","message":{"content":"Caveat: the messages below"}}`,
		`{"type":"user","message":{"content":"<pasted text>"}}`,
		`{"type":"assistant","message":{"id":"m2","model":"m","content":[{"type":"text","text":" done "}]}}`,
	}
	path := filepath.Join(t.TempDir(), "stem.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	r := NewTranscriptReader(agentwire.Claude, t.TempDir())
	d, err := r.DigestFile(path, nil, "file")
	if err != nil {
		t.Fatal(err)
	}
	if d.SessionID != "stem" || d.Turns != 2 || d.Last[0].Prompt != "hello" || d.Last[0].Tools != 1 ||
		!d.Truncated || len([]rune(d.Last[0].Text)) != session.DefaultMaxChars || d.Last[1].Text != "done" {
		t.Fatalf("%d %q %+v", d.Turns, d.SessionID, d.Last[1])
	}
}

func TestClaudeFind(t *testing.T) {
	home := t.TempDir()
	for i, dir := range []string{"-a", "-b"} {
		p := filepath.Join(home, ".claude", "projects", dir, "abc.jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(time.Duration(i-5) * time.Hour)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	r, err := ForHarness(Claude, home)
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := r.(*TranscriptReader)
	if !ok {
		t.Fatalf("reader type %T", r)
	}
	if tr.harness != agentwire.Claude || tr.home != filepath.Join(home, ".claude") {
		t.Fatalf("reader = %+v", tr)
	}
	if p, err := tr.Find("abc"); err != nil || filepath.Base(filepath.Dir(p)) != "-b" {
		t.Fatal(p, err)
	}
	for _, bad := range []string{"nope", "", "*", "../x"} {
		if _, err := tr.Find(bad); !errors.Is(err, ErrNoSession) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := ForHarness("omp", home); err == nil || !strings.Contains(err.Error(), "Only claude and codex are supported.") {
		t.Fatal(err)
	}
}
