package transcript

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/usage"
)

type claudeGolden struct {
	Rows    []usage.TokenUsage `json:"rows"`
	Spans   []usage.AgentSpan  `json:"spans"`
	Refused []string           `json:"refused"`
}

type claudeFixture struct {
	rel  string
	data string
}

// TestClaudeReaderMatchesOldRows compares the rows, spans and refusals of the agent-wire Claude reader
// with the golden files recorded from the old Claude parser.
func TestClaudeReaderMatchesOldRows(t *testing.T) {
	cases := []struct {
		name  string
		files func(t *testing.T) []claudeFixture
	}{
		{"main", func(t *testing.T) []claudeFixture {
			b, err := os.ReadFile(filepath.Join("testdata", "claude", "main.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			return []claudeFixture{{"-p/11111111-aaaa-4bbb-8ccc-000000000001.jsonl", string(b)}}
		}},
		{"model_tool", mainSpanCase("model_tool.jsonl")},
		{"parallel", mainSpanCase("parallel.jsonl")},
		{"refused", mainSpanCase("refused.jsonl")},
		{"background", mainSpanCase("background.jsonl")},
		{"background_agent", mainSpanCase("background_agent.jsonl")},
		{"subagent", func(t *testing.T) []claudeFixture {
			meta, _ := os.ReadFile(filepath.Join("testdata", "claude", "agent-a1.meta.json"))
			return []claudeFixture{
				{"-p/s-1/subagents/agent-a7.jsonl", readFixture(t, "subagent.jsonl")},
				{"-p/s-1/subagents/agent-a7.meta.json", string(meta)},
			}
		}},
		{"session", func(t *testing.T) []claudeFixture {
			plain := strings.NewReplacer("OVERSIRE-862", "the parser", "/w/.wt/oversire-862/", "/w/", "msg_s", "msg_t", "toolu_e1", "toolu_e2").
				Replace(readFixture(t, "subagent.jsonl"))
			return []claudeFixture{
				{"-p/s-1.jsonl", readFixture(t, "background_agent.jsonl")},
				{"-p/s-1/subagents/agent-a7.jsonl", readFixture(t, "subagent.jsonl")},
				{"-p/s-1/subagents/agent-a7.meta.json", `{"agentType":"general-purpose","description":"Review","toolUseId":"toolu_bg"}`},
				{"-p/s-1/subagents/agent-a8.jsonl", plain},
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.clock = now
			at := now.Add(-time.Hour)
			files := tc.files(t)
			for _, f := range files {
				r.write(f.rel, at, f.data)
			}
			r.scan(r.capture(), true)
			var refused []string
			for _, f := range files {
				if !strings.HasSuffix(f.rel, ".jsonl") {
					continue
				}
				tr, err := agentwire.TranscriptAt(agentwire.Claude, filepath.Join(r.root, f.rel))
				if err != nil {
					t.Fatal(err)
				}
				read, err := agentwire.ReadTranscript(context.Background(), tr, agentwire.TranscriptCursor{}, agentwire.TranscriptOptions{Final: true})
				if err != nil {
					t.Fatal(err)
				}
				for _, ev := range read.Events {
					if ev.Type == agentwire.EventTool && ev.Tool != nil && ev.Refused {
						refused = append(refused, "claude:"+ev.ID)
					}
				}
			}
			sort.Strings(refused)
			if refused == nil {
				refused = []string{}
			}
			got := claudeGolden{Rows: sortedTokens(r.store.rows), Spans: sortedAgentSpans(r.store.spans), Refused: refused}
			b, err := os.ReadFile(filepath.Join("testdata", "claude", "golden", tc.name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var want claudeGolden
			if err := json.Unmarshal(b, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				t.Fatalf("rows or spans differ\nwant: %s\ngot: %s", b, gotJSON)
			}
		})
	}
}

func mainSpanCase(name string) func(t *testing.T) []claudeFixture {
	return func(t *testing.T) []claudeFixture {
		return []claudeFixture{{"-p/s-1.jsonl", readFixture(t, name)}}
	}
}

func sortedTokens(m map[string]usage.TokenUsage) []usage.TokenUsage {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]usage.TokenUsage, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}

func sortedAgentSpans(m map[string]usage.AgentSpan) []usage.AgentSpan {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]usage.AgentSpan, 0, len(keys))
	for _, k := range keys {
		out = append(out, m[k])
	}
	return out
}
