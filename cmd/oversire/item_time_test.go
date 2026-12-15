package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/items/{key}/time", "item time")
	coverRoute("GET /v1/items/{key}/spans", "item time")
}

// timeDaemon answers the two time routes of OVERSIRE-862 and keeps the queries.
type timeDaemon struct {
	mu      sync.Mutex
	queries map[string][]url.Values
	raw     string
	spans   []wire.AgentSpan
}

func (d *timeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.queries[r.URL.Path] = append(d.queries[r.URL.Path], r.URL.Query())
	switch r.URL.Path {
	case "/v1/items/OVERSIRE-862/time":
		w.Write([]byte(d.raw))
	case "/v1/items/OVERSIRE-862/spans":
		after := r.URL.Query().Get("after")
		// Two pages: the first holds the first span.
		if after == "0" {
			json.NewEncoder(w).Encode(wire.AgentSpanPage{Spans: d.spans[:1], Next: 1, More: true})
			return
		}
		json.NewEncoder(w).Encode(wire.AgentSpanPage{Spans: d.spans[1:], Next: 2})
	default:
		http.NotFound(w, r)
	}
}

var timeT0 = time.Date(2026, 12, 13, 19, 31, 5, 874e6, time.UTC)

func timePage() wire.AgentTimePage {
	split := wire.AgentTimeSplit{Model: 120000, Machine: 414000, Remote: 528000, Tool: 20000}
	ci := wire.AgentSpan{ID: "cmd:ci", Start: timeT0, End: timeT0.Add(528 * time.Second), Kind: wire.SpanRemote, Sub: "ci", Name: "oversire ci wait",
		Subagent: "a4f1"}
	return wire.AgentTimePage{Key: "OVERSIRE-862", Total: split, ActiveMs: 1082000, OpenMs: 1200000, IdleMs: 118000, First: timeT0,
		Last: timeT0.Add(20 * time.Minute), Phases: []wire.AgentTimePhase{{Phase: wire.UsageWork, Time: split}},
		Items:   []wire.AgentTimeItem{{Item: "OVERSIRE-862", Time: split, ActiveMs: 1082000, OpenMs: 1200000, First: timeT0, Tie: wire.TieSession}},
		Agents:  []wire.AgentTimeAgent{{Session: "s1", Phase: wire.UsageWork, Time: split, First: timeT0, Last: timeT0.Add(20 * time.Minute), Spans: 4}},
		Machine: []wire.AgentTimeSub{{Sub: "test", Ms: 414000}}, Remote: []wire.AgentTimeSub{{Sub: "ci", Ms: 528000}},
		Longest: []wire.AgentSpan{ci}}
}

func newTimeCLI(t *testing.T) (*timeDaemon, func(args ...string) (string, error)) {
	c, out, _ := testCLI(t, "")
	c.clock = func() time.Time { return usageNow }
	c.zone = time.UTC
	raw, _ := json.Marshal(timePage())
	d := &timeDaemon{queries: map[string][]url.Values{}, raw: string(raw), spans: []wire.AgentSpan{
		{ID: "claude:m", Start: timeT0, End: timeT0.Add(2 * time.Second), Kind: wire.SpanModel, Sub: "response", Item: "OVERSIRE-862", Source: wire.SpanTranscript},
		{ID: "hook:p", Start: timeT0.Add(3 * time.Second), End: timeT0.Add(9 * time.Second), Kind: wire.SpanYou, Sub: "approval", Name: "Bash",
			Approx: true, Item: "OVERSIRE-862", Source: wire.SpanHook},
	}}
	fakeDaemon(t, c, d)
	return d, func(args ...string) (string, error) {
		out.Reset()
		err := c.dispatch(context.Background(), args)
		return out.String(), err
	}
}

func TestItemTimePrints(t *testing.T) {
	d, run := newTimeCLI(t)
	out, err := run("item", "time", "oversire-862")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OVERSIRE-862  agent time 18m 02s", "\nremote  8m 48s  48%", "\nmachine 6m 54s", "MACHINE BY COMMAND", "oversire ci wait", "remote·ci"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "TIED BY") {
		t.Errorf("the item rows without --tree:\n%s", out)
	}

	out, err = run("item", "time", "OVERSIRE-862", "--json")
	if err != nil || strings.TrimSpace(out) != d.raw {
		t.Fatalf("json %v\n%s", err, out)
	}

	if _, err = run("item", "time", "OVERSIRE-862", "--tree", "--wall", "--agent", "main", "--since", "2026-12-13", "--until", "2026-12-13T20:00:00Z"); err != nil {
		t.Fatal(err)
	}
	qs := d.queries["/v1/items/OVERSIRE-862/time"]
	wantQuery(t, qs[len(qs)-1], "tree=1&wall=1&agent=main&since=2026-12-13T00:00:00Z&until=2026-12-13T20:00:00Z")

	if _, err = run("item", "time", "OVERSIRE-862", "--until", "2026-12-13"); err != nil {
		t.Fatal(err)
	}
	qs = d.queries["/v1/items/OVERSIRE-862/time"]
	wantQuery(t, qs[len(qs)-1], "until=2026-12-14T00:00:00Z")
}

func TestItemTimeSpans(t *testing.T) {
	d, run := newTimeCLI(t)
	out, err := run("item", "time", "OVERSIRE-862", "--spans", "--agent", "a1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"model·response", "you·approval", "≈ 6s", "Bash", "hook"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	qs := d.queries["/v1/items/OVERSIRE-862/spans"]
	if len(qs) != 2 || qs[0].Get("agent") != "a1" || qs[1].Get("after") != "1" || qs[1].Get("limit") != "500" {
		t.Fatalf("%v", qs)
	}
	out, err = run("item", "time", "OVERSIRE-862", "--spans", "--json")
	var page wire.AgentSpanPage
	if err != nil || json.Unmarshal([]byte(out), &page) != nil || len(page.Spans) != 2 {
		t.Fatalf("%v %s", err, out)
	}
}

func TestItemTimeBadKey(t *testing.T) {
	_, run := newTimeCLI(t)
	for _, args := range [][]string{{"item", "time", "not a key"}, {"item", "time"}, {"item", "time", "OVERSIRE-862", "--since", "soon"}} {
		_, err := run(args...)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(err.Error(), "oversire item time <KEY>") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemTimeOldDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.NotFoundHandler())
	err := c.dispatch(context.Background(), []string{"item", "time", "OVERSIRE-862"})
	if err == nil || !strings.Contains(err.Error(), "Update it") {
		t.Fatalf("%v", err)
	}
}

func TestAgentDur(t *testing.T) {
	for ms, want := range map[int64]string{820: "820 ms", 42_000: "42s", 1_082_000: "18m 02s", 3_840_000: "1h 04m"} {
		if got := agentDur(ms); got != want {
			t.Errorf("%d: %q, want %q", ms, got, want)
		}
	}
}
