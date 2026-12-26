package usage

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T, parts ...string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "contract", "fixtures"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func addSpans(t *testing.T, s *Store, rows ...AgentSpan) {
	t.Helper()
	if _, err := s.AppendSpans(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
}

func timeOf(t *testing.T, s *Store, q TimeQuery) AgentTimePage {
	t.Helper()
	p, err := s.Time(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// sameJSON compares the JSON of got with want, as values.
func sameJSON(t *testing.T, got any, want []byte) {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if err := json.Unmarshal(g, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		pretty, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("got\n%s\nwant\n%s", pretty, want)
	}
}

// tspan is a span of the lane (session, subagent) of the main test item.
func tspan(id string, kind SpanKind, from, to time.Duration, session, subagent, item string) AgentSpan {
	return AgentSpan{ID: id, Start: storeT0.Add(from), End: storeT0.Add(to), Machine: "mini", Harness: "claude", Session: session,
		Subagent: subagent, Kind: kind, Source: SpanTranscript, Item: item, Phase: UsageWork}
}

func TestStoreTimeOfItem(t *testing.T) {
	s := open(t)
	paths, _ := filepath.Glob(filepath.Join("..", "..", "contract", "fixtures", "agent-span", "*.json"))
	if len(paths) == 0 {
		t.Fatal("no agent-span fixtures")
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var sp AgentSpan
		if err := json.Unmarshal(data, &sp); err != nil {
			t.Fatal(err)
		}
		addSpans(t, s, sp)
	}
	sameJSON(t, timeOf(t, s, TimeQuery{Item: "OVERSIRE-862"}), fixture(t, "agent-time-page", "item.json"))
}

func TestStoreTimeEpicWall(t *testing.T) {
	want := fixture(t, "agent-time-page", "epic-wall.json")
	var page AgentTimePage
	if err := json.Unmarshal(want, &page); err != nil {
		t.Fatal(err)
	}
	// Each span of the fixture holds no other span, so the longest list holds all its spans.
	s := open(t)
	addSpans(t, s, page.Longest...)
	sameJSON(t, timeOf(t, s, TimeQuery{Item: "OVERSIRE-860", Tree: true, Wall: true}), want)
}

func TestStoreTimeTreeNotTied(t *testing.T) {
	s := open(t)
	sub := tspan("claude:a", SpanModel, 0, 10*time.Second, "s1", "", "OVERSIRE-2")
	sub.ParentItem = "OVERSIRE-1"
	none := tspan("claude:c", SpanModel, 10*time.Second, 12*time.Second, "s1", "", "")
	onlyParent := tspan("claude:b", SpanTool, 15*time.Second, 20*time.Second, "s1", "", "")
	onlyParent.ParentItem = "OVERSIRE-1"
	other := tspan("claude:d", SpanModel, 0, time.Minute, "s9", "", "")
	addSpans(t, s, sub, onlyParent, none, other)

	p := timeOf(t, s, TimeQuery{Item: "OVERSIRE-1", Tree: true})
	if len(p.Items) != 3 {
		t.Fatalf("%+v", p.Items)
	}
	rows := map[string]int64{}
	for _, r := range p.Items {
		rows[r.Item] = r.Time.Active()
	}
	if rows["OVERSIRE-2"] != 10000 || rows["OVERSIRE-1"] != 5000 || rows[""] != 2000 || p.Items[2].Item != "" {
		t.Fatalf("%+v", p.Items)
	}
	if p.Total.Active() != 17000 {
		t.Fatalf("the session of another item counts: %+v", p.Total)
	}
	if p := timeOf(t, s, TimeQuery{Item: "OVERSIRE-1"}); len(p.Items) != 1 || p.Items[0].Item != "OVERSIRE-1" || p.Items[0].Time.Active() != 0 {
		t.Fatalf("no tree: %+v", p.Items)
	}
}

// notTied gives the active ms of the row "" of the tree of OVERSIRE-1.
func notTied(t *testing.T, s *Store) int64 {
	t.Helper()
	for _, r := range timeOf(t, s, TimeQuery{Item: "OVERSIRE-1", Tree: true}).Items {
		if r.Item == "" {
			return r.Time.Active()
		}
	}
	return 0
}

// member is a span of s1 on OVERSIRE-2, an item of OVERSIRE-1.
func member(id string, from, to time.Duration) AgentSpan {
	sp := tspan(id, SpanModel, from, to, "s1", "", "OVERSIRE-2")
	sp.ParentItem = "OVERSIRE-1"
	return sp
}

func TestStoreTimeTreeNotTiedOnlyInTheWindow(t *testing.T) {
	s := open(t)
	addSpans(t, s, member("claude:m1", time.Hour, time.Hour+20*time.Minute), member("claude:m2", time.Hour+40*time.Minute, 2*time.Hour),
		tspan("claude:before", SpanModel, 0, time.Minute, "s1", "", ""),
		tspan("claude:in", SpanModel, time.Hour+30*time.Minute, time.Hour+32*time.Minute, "s1", "", ""),
		tspan("claude:after", SpanModel, 5*time.Hour, 5*time.Hour+time.Minute, "s1", "", ""))
	if got := notTied(t, s); got != (2 * time.Minute).Milliseconds() {
		t.Fatalf("not tied %d ms", got)
	}
}

func TestStoreTimeTreeNotTiedWindowFromActions(t *testing.T) {
	s := open(t)
	addSpans(t, s, member("claude:m1", time.Hour, 2*time.Hour),
		tspan("claude:in", SpanModel, 2*time.Hour+45*time.Minute, 2*time.Hour+47*time.Minute, "s1", "", ""),
		tspan("claude:after", SpanModel, 3*time.Hour+30*time.Minute, 3*time.Hour+31*time.Minute, "s1", "", ""))
	created := draft("plane:1", "item.created", "OVERSIRE-2")
	created.At, created.ParentItem, created.Actor = storeT0.Add(3*time.Hour), "OVERSIRE-1", "claude s1"
	other := draft("plane:2", "item.updated", "OVERSIRE-2")
	other.At, other.ParentItem, other.Actor = storeT0.Add(4*time.Hour), "OVERSIRE-1", "claude s9"
	appendRows(t, s, created, other)
	if got := notTied(t, s); got != (2 * time.Minute).Milliseconds() {
		t.Fatalf("not tied %d ms", got)
	}
}

func TestStoreTimeItemRow(t *testing.T) {
	s := open(t)
	a := tspan("claude:a", SpanModel, 0, 10*time.Second, "s1", "", "OVERSIRE-5")
	a.Tie = TieSession
	b := tspan("claude:b", SpanTool, 5*time.Second, 25*time.Second, "s2", "", "OVERSIRE-5")
	b.Tie = TieTask
	c := tspan("claude:c", SpanModel, 40*time.Second, 41*time.Second, "s1", "", "OVERSIRE-5")
	c.Tie = TieSession
	addSpans(t, s, a, b, c)
	p := timeOf(t, s, TimeQuery{Item: "OVERSIRE-5"})
	r := p.Items[0]
	if !r.First.Equal(storeT0) || !r.Last.Equal(storeT0.Add(41*time.Second)) || r.OpenMs != 41000 || r.ActiveMs != 26000 || r.Tie != TieTask {
		t.Fatalf("%+v", r)
	}
	if p.ActiveMs != 26000 || p.IdleMs != 15000 || p.Total.Active() != 31000 || len(p.Agents) != 2 {
		t.Fatalf("%+v", p)
	}
}

func TestStoreTimeAgentFilter(t *testing.T) {
	s := open(t)
	wait := tspan("claude:w", SpanSubagent, 0, 30*time.Second, "s1", "", "OVERSIRE-5")
	wait.WaitsOn = "a1"
	addSpans(t, s, tspan("claude:m", SpanModel, 0, time.Second, "s1", "", "OVERSIRE-5"), wait,
		tspan("claude:r", SpanTool, 2*time.Second, 4*time.Second, "s1", "a1", "OVERSIRE-5"),
		tspan("claude:x", SpanTool, 5*time.Second, 8*time.Second, "s1", "a2", "OVERSIRE-5"))
	lanes := func(agent string) []string {
		var out []string
		for _, a := range timeOf(t, s, TimeQuery{Item: "OVERSIRE-5", Agent: agent}).Agents {
			out = append(out, a.Subagent)
		}
		return out
	}
	if got := lanes(""); !reflect.DeepEqual(got, []string{"", "a1", "a2"}) {
		t.Fatalf("all %v", got)
	}
	if got := lanes(AgentMain); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("main %v", got)
	}
	if got := lanes("a1"); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Fatalf("a1 %v", got)
	}
	main := timeOf(t, s, TimeQuery{Item: "OVERSIRE-5", Agent: AgentMain})
	if main.Agents[0].Spans != 2 || main.Total.Active() != 1000 {
		t.Fatalf("the wait on a subagent counts: %+v", main.Agents[0])
	}
}

func TestStoreTimeRange(t *testing.T) {
	s := open(t)
	addSpans(t, s, tspan("claude:m", SpanModel, 0, 10*time.Second, "s1", "", "OVERSIRE-5"),
		tspan("claude:n", SpanModel, 20*time.Second, 30*time.Second, "s1", "", "OVERSIRE-5"))
	p := timeOf(t, s, TimeQuery{Item: "OVERSIRE-5", Since: storeT0.Add(5 * time.Second), Until: storeT0.Add(25 * time.Second)})
	if p.Total.Model != 10000 || !p.First.Equal(storeT0.Add(5*time.Second)) || !p.Last.Equal(storeT0.Add(25*time.Second)) || p.OpenMs != 20000 {
		t.Fatalf("%+v", p)
	}
}

func TestStoreTimeLongestAndWaits(t *testing.T) {
	s := open(t)
	bash := tspan("claude:bash", SpanMachine, 0, 60*time.Second, "s1", "", "OVERSIRE-5")
	bash.Sub = "test"
	perm := tspan("hook:p", SpanYou, time.Second, 5*time.Second, "s1", "", "OVERSIRE-5")
	perm.Sub, perm.Name = "approval", "Bash"
	ask := tspan("claude:q", SpanYou, 70*time.Second, 90*time.Second, "s1", "", "OVERSIRE-5")
	ask.Sub, ask.Name = "question", "AskUserQuestion"
	review := tspan("cmd:r", SpanRemote, 100*time.Second, 110*time.Second, "s1", "", "OVERSIRE-5")
	review.Sub, review.Host = "review", "github.com"
	addSpans(t, s, bash, perm, ask, review)
	p := timeOf(t, s, TimeQuery{Item: "OVERSIRE-5"})
	if len(p.Longest) != 3 || p.Longest[0].ID != "claude:q" || p.Longest[1].ID != "cmd:r" || p.Longest[2].ID != "hook:p" {
		t.Fatalf("longest %+v", p.Longest)
	}
	if p.Waits.Approvals.Count != 1 || p.Waits.Questions.TotalMs != 20000 || p.Waits.Reviews == nil || p.Waits.Reviews.TotalMs != 10000 {
		t.Fatalf("waits %+v", p.Waits)
	}
	if len(p.Machine) != 1 || p.Machine[0].Ms != 56000 || len(p.Remote) != 1 || p.Remote[0].Host != "github.com" {
		t.Fatalf("subs %+v %+v", p.Machine, p.Remote)
	}
}

func TestParseTimeQuery(t *testing.T) {
	q, err := ParseTimeQuery("oversire-5", url.Values{"tree": {"1"}, "wall": {"true"}, "agent": {"main"}, "since": {"2026-12-13T19:31:05.874Z"}})
	if err != nil || q.Item != "OVERSIRE-5" || !q.Tree || !q.Wall || q.Agent != "main" || q.Since.UnixMilli()%1000 != 874 {
		t.Fatalf("%+v %v", q, err)
	}
	for _, v := range []url.Values{{"tree": {"yes"}}, {"since": {"2026-12-13"}}, {"since": {"2026-12-13T10:00:00Z"}, "until": {"2026-12-13T09:00:00Z"}}} {
		if _, err := ParseTimeQuery("OVERSIRE-5", v); err == nil {
			t.Errorf("%v: no error", v)
		}
	}
	// With more than one bad value, the error always names the first one.
	bad := url.Values{"tree": {"x"}, "wall": {"y"}, "since": {"z"}, "until": {"z"}}
	for _, name := range []string{"tree", "wall", "since", "until"} {
		for range 20 {
			if _, err := ParseTimeQuery("OVERSIRE-5", bad); err == nil || !strings.Contains(err.Error(), name+" ") {
				t.Fatalf("%v, want an error of %s", err, name)
			}
		}
		bad.Del(name)
	}
	if _, err := ParseTimeQuery("a b", nil); err == nil {
		t.Error("a bad key gives no error")
	}
}
