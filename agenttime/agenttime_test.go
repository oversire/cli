package agenttime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

var t0 = time.Date(2026, 12, 13, 19, 0, 0, 0, time.UTC)

func span(id string, kind wire.SpanKind, from, to time.Duration) wire.AgentSpan {
	return wire.AgentSpan{ID: id, Kind: kind, Start: t0.Add(from), End: t0.Add(to), Machine: "mini", Harness: "claude", Session: "s1",
		Source: wire.SpanTranscript}
}

func TestFlattenChildWins(t *testing.T) {
	bash := span("claude:bash", wire.SpanMachine, 0, 10*time.Second)
	ci := span("cmd:ci", wire.SpanRemote, 2*time.Second, 8*time.Second)
	ci.Parent = bash.ID
	segs := Flatten([]wire.AgentSpan{ci, bash})
	if got := Split(segs, time.Time{}, time.Time{}); got != (wire.AgentTimeSplit{Machine: 4000, Remote: 6000}) {
		t.Fatalf("%+v", got)
	}
	if len(segs) != 3 || segs[0].Span != bash.ID || segs[1].Span != ci.ID || segs[2].Span != bash.ID {
		t.Fatalf("%+v", segs)
	}
	// A child of a lower rank still wins inside its parent.
	model := span("claude:m", wire.SpanModel, 2*time.Second, 8*time.Second)
	model.Parent = "claude:you"
	you := span("claude:you", wire.SpanYou, 0, 10*time.Second)
	if got := Split(Flatten([]wire.AgentSpan{you, model}), time.Time{}, time.Time{}); got != (wire.AgentTimeSplit{Model: 6000, You: 4000}) {
		t.Fatalf("%+v", got)
	}
}

func TestFlattenPrecedence(t *testing.T) {
	model := span("claude:m", wire.SpanModel, 0, 6*time.Second)
	read := span("claude:r", wire.SpanTool, 4*time.Second, 10*time.Second)
	if got := Split(Flatten([]wire.AgentSpan{model, read}), time.Time{}, time.Time{}); got != (wire.AgentTimeSplit{Model: 4000, Tool: 6000}) {
		t.Fatalf("overlap: %+v", got)
	}
	bash := span("claude:bash", wire.SpanMachine, 0, 10*time.Second)
	perm := span("hook:perm", wire.SpanYou, time.Second, 3*time.Second)
	if got := Split(Flatten([]wire.AgentSpan{bash, perm}), time.Time{}, time.Time{}); got != (wire.AgentTimeSplit{Machine: 8000, You: 2000}) {
		t.Fatalf("hook inside: %+v", got)
	}
	// The same interval: the rank decides.
	a, b := span("x:a", wire.SpanMachine, 0, time.Second), span("x:b", wire.SpanRemote, 0, time.Second)
	if segs := Flatten([]wire.AgentSpan{a, b}); len(segs) != 1 || segs[0].Kind != wire.SpanRemote {
		t.Fatalf("%+v", segs)
	}
}

func TestFlattenSkipsSubagentWaits(t *testing.T) {
	wait := span("claude:task", wire.SpanSubagent, 0, time.Minute)
	wait.WaitsOn = "a1"
	odd := span("claude:odd", "nap", 0, time.Minute)
	read := span("claude:r", wire.SpanTool, 10*time.Second, 11*time.Second)
	spans := []wire.AgentSpan{wait, odd, read}
	if got := Split(Flatten(spans), time.Time{}, time.Time{}); got != (wire.AgentTimeSplit{Tool: 1000}) {
		t.Fatalf("%+v", got)
	}
	if w := Waits(spans); len(w) != 1 || w[0].ID != wait.ID {
		t.Fatalf("%+v", w)
	}
	if Flatten(nil) != nil {
		t.Fatal("no spans gives segments")
	}
}

func TestSplitClipsToTheWindow(t *testing.T) {
	segs := Flatten([]wire.AgentSpan{span("claude:m", wire.SpanModel, 0, 10*time.Second)})
	if got := Split(segs, t0.Add(2*time.Second), t0.Add(5*time.Second)); got != (wire.AgentTimeSplit{Model: 3000}) {
		t.Fatalf("%+v", got)
	}
	if got := Split(segs, time.Time{}, t0.Add(4*time.Second)); got.Model != 4000 {
		t.Fatalf("%+v", got)
	}
	if got := Split(segs, t0.Add(10*time.Second), time.Time{}); !got.IsZero() {
		t.Fatalf("%+v", got)
	}
}

// TestFlattenGivesTheFixtureLanes checks the rule against the lanes of agent-time-page/item.json.
func TestFlattenGivesTheFixtureLanes(t *testing.T) {
	paths, _ := filepath.Glob(filepath.Join("..", "contract", "fixtures", "agent-span", "*.json"))
	lanes := map[[2]string][]wire.AgentSpan{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var s wire.AgentSpan
		if err := wire.Decode(data, &s); err != nil {
			t.Fatal(err)
		}
		if s.Item == "OVERSIRE-862" {
			k := [2]string{s.Session, s.Subagent}
			lanes[k] = append(lanes[k], s)
		}
	}
	data, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", "agent-time-page", "item.json"))
	if err != nil {
		t.Fatal(err)
	}
	var page wire.AgentTimePage
	if err := json.Unmarshal(data, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Agents) != len(lanes) {
		t.Fatalf("%d lanes, want %d", len(lanes), len(page.Agents))
	}
	for _, a := range page.Agents {
		if got := Split(Flatten(lanes[[2]string{a.Session, a.Subagent}]), time.Time{}, time.Time{}); got != a.Time {
			t.Errorf("lane %q: %+v, want %+v", a.Subagent, got, a.Time)
		}
	}
}
