package usage

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var tieT0 = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

// homes: epics maps an item (or an epic key to itself) to its epic, parents maps an item to its parent.
type homes struct{ epics, parents map[string]string }

func (h homes) EpicOf(item string) string   { return h.epics[item] }
func (h homes) ParentOf(item string) string { return h.parents[item] }

var testHomes = homes{
	epics:   map[string]string{"EPIC-AAA111": "EPIC-AAA111", "S-1": "EPIC-AAA111", "S-2": "EPIC-AAA111", "S-3": "EPIC-AAA111"},
	parents: map[string]string{"S-2": "S-1", "S-3": "S-1", "P-2": "P-1"},
}

// tieSpan is a model span of the lane sub, from..to minutes after tieT0.
func tieSpan(id, sub string, from, to int) AgentSpan {
	return AgentSpan{ID: id, Start: tieT0.Add(time.Duration(from) * time.Minute), End: tieT0.Add(time.Duration(to) * time.Minute),
		Session: "s1", Subagent: sub, Kind: SpanModel}
}

func tied(sp AgentSpan, item string, tie SpanTie) AgentSpan {
	sp.Item, sp.Tie = item, tie
	return sp
}

func act(kind, item string, min int) Action {
	return Action{At: tieT0.Add(time.Duration(min) * time.Minute), Kind: kind, Item: item}
}

// result gives "id=item/tie" for each span after the changes, in span order.
func result(s Session) string {
	changes := map[string]Change{}
	for _, c := range Infer(s) {
		changes[c.ID] = c
	}
	var out []string
	for _, sp := range s.Spans {
		item, tie := sp.Item, sp.Tie
		if c, ok := changes[sp.ID]; ok {
			item, tie = c.Item, c.Tie
		}
		out = append(out, fmt.Sprintf("%s=%s/%s", sp.ID, item, tie))
	}
	return strings.Join(out, " ")
}

func TestInferKeepsFixedTies(t *testing.T) {
	s := Session{Spans: []AgentSpan{tied(tieSpan("a", "", 0, 1), "T-1", TieTask), tied(tieSpan("b", "", 2, 3), "T-2", "future"),
		tied(tieSpan("c", "", 4, 5), "T-3", "")}, Actions: []Action{act("item.created", "X-1", 3)}, Homes: testHomes}
	if c := Infer(s); len(c) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestInferRuleOrder(t *testing.T) {
	cases := []struct {
		name string
		s    Session
		want string
	}{
		{"manual wins over action", Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1)}, Actions: []Action{act("item.updated", "A-1", 2)},
			Manual: []Manual{{Item: "M-1"}}}, "a=M-1/manual"},
		{"epic wins over keys", Session{Spans: []AgentSpan{tieSpan("a", "sub", 0, 1)}, Tasks: map[string]string{"sub": "docs of epic aaa111 S-1 S-2"},
			Epics: []Epic{{Key: "EPIC-AAA111", Hex: "00aaa111"}}}, "a=EPIC-AAA111/epic"},
		{"keys wins over parent", Session{Spans: []AgentSpan{withWait(tied(tieSpan("w", "", 0, 9), "P-9", TieTask), "sub"), tieSpan("a", "sub", 1, 2)},
			Tasks: map[string]string{"sub": "P-1 and P-2"}}, "w=P-9/task a=P-1/keys"},
		{"parent wins over action", Session{Spans: []AgentSpan{withWait(tied(tieSpan("w", "", 0, 9), "P-9", TieTask), "sub"), tieSpan("a", "sub", 1, 2)},
			Actions: []Action{act("item.updated", "A-1", 2)}}, "w=P-9/task a=P-9/parent"},
		{"action wins over created", Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1)},
			Actions: []Action{act("item.updated", "A-1", 2), act("item.created", "C-1", 40)}}, "a=A-1/action"},
		{"created wins over orchestrator", Session{Spans: []AgentSpan{tieSpan("a", "", 100, 101)},
			Actions: []Action{act("epic.created", "EPIC-AAA111", 0), act("item.created", "C-1", 200), {At: tieT0.Add(300 * time.Minute),
				Kind: "epic.item_added", Item: "S-1", ParentItem: "EPIC-AAA111"}}}, "a=C-1/created"},
		{"orchestrator wins over carry", Session{Spans: []AgentSpan{tied(tieSpan("t", "", 40, 41), "T-1", TieTask), tieSpan("a", "", 50, 51)},
			Actions: []Action{act("epic.created", "EPIC-AAA111", 0), {At: tieT0.Add(200 * time.Minute), Kind: "epic.item_added", Item: "S-1",
				ParentItem: "EPIC-AAA111"}}}, "t=T-1/task a=EPIC-AAA111/orchestrator"},
		{"carry last", Session{Spans: []AgentSpan{tied(tieSpan("t", "", 0, 1), "T-1", TieTask), tieSpan("a", "", 10, 11)}}, "t=T-1/task a=T-1/carry"},
	}
	for _, c := range cases {
		c.s.Homes = testHomes
		if got := result(c.s); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func withWait(sp AgentSpan, sub string) AgentSpan {
	sp.Kind, sp.WaitsOn = SpanSubagent, sub
	return sp
}

func TestInferParentTakesTheTaskSpanItem(t *testing.T) {
	// The task span of the main lane has an inferred item: the subagent takes it.
	s := Session{Spans: []AgentSpan{withWait(tieSpan("w", "", 0, 90), "sub"), tieSpan("a", "sub", 60, 61)},
		Actions: []Action{act("item.updated", "A-1", 0)}, Homes: testHomes}
	if got := result(s); got != "w=A-1/action a=A-1/parent" {
		t.Fatal(got)
	}
}

func TestInferEpicFromTaskShortID(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "sub", 0, 1)}, Tasks: map[string]string{"sub": "Write the docs of epic 477141"},
		Epics: []Epic{{Key: "EPIC-544694D950EE", Hex: "0000000000000000000000000a477141"}, {Key: "EPIC-B", Hex: "ffff"}}, Homes: testHomes}
	if got := result(s); got != "a=EPIC-544694D950EE/epic" {
		t.Fatal(got)
	}
}

func TestEpicInMatchesTailAndKey(t *testing.T) {
	epics := []Epic{{Key: "EPIC-A", Hex: "11477141"}, {Key: "EPIC-B", Hex: "22477141"}, {Key: "EPIC-C", Hex: "99123456"}}
	cases := map[string]string{
		"epic 123456":                       "EPIC-C",
		"epic 477141":                       "", // two epics end in it
		"see EPIC-544694D950EE":             "EPIC-544694D950EE",
		"epic-c4d950 and 123456":            "",
		"a facade in the decade":            "",
		"EPIC-544694D950EE and EPIC-12345A": "",
		"no epic here 12345":                "",
	}
	for text, want := range cases {
		if got := EpicIn(text, epics); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestInferKeysGiveTheCommonEpic(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "sub", 0, 1)}, Tasks: map[string]string{"sub": "Check S-1 and S-3"}, Homes: testHomes}
	if got := result(s); got != "a=EPIC-AAA111/keys" {
		t.Fatal(got)
	}
	s.Tasks["sub"] = "Check S-1 and X-7"
	if got := result(s); got != "a=/" {
		t.Fatal(got)
	}
}

func TestInferActionOneItem(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1), tieSpan("b", "", 100, 101)}, Actions: []Action{act("comment.created", "A-1", 30)},
		Homes: testHomes}
	if got := result(s); got != "a=A-1/action b=/" {
		t.Fatal(got)
	}
}

func TestInferActionManyItemsGiveTheEpic(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1)},
		Actions: []Action{act("item.created", "S-2", 5), act("item.created", "S-3", 6), act("epic.created", "EPIC-AAA111", 7)}, Homes: testHomes}
	if got := result(s); got != "a=EPIC-AAA111/action" {
		t.Fatal(got)
	}
}

func TestInferActionMostActions(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1)},
		Actions: []Action{act("item.updated", "X-1", 2), act("item.updated", "Y-1", 20), act("item.updated", "Y-1", 25)}, Homes: testHomes}
	if got := result(s); got != "a=Y-1/action" {
		t.Fatal(got)
	}
	// The same count: the nearest action wins.
	s.Actions = s.Actions[:2]
	if got := result(s); got != "a=X-1/action" {
		t.Fatal(got)
	}
}

func TestInferCreatedTiesTheTimeBefore(t *testing.T) {
	// c is near the creations, so the action rule ties it to the same epic. That does not stop the rule for a and b.
	s := Session{Spans: []AgentSpan{tieSpan("a", "", 0, 10), tieSpan("b", "", 20, 40), tieSpan("c", "", 70, 80)},
		Actions: []Action{act("epic.created", "EPIC-AAA111", 90), act("item.created", "S-1", 92), act("item.created", "S-2", 93)}, Homes: testHomes}
	if got := result(s); got != "a=EPIC-AAA111/created b=EPIC-AAA111/created c=EPIC-AAA111/action" {
		t.Fatal(got)
	}
}

func TestInferCreatedStopsAtTheLastTiedSpan(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1), tied(tieSpan("t", "", 60, 61), "T-1", TieLedger), tieSpan("b", "", 100, 101)},
		Actions: []Action{act("item.created", "C-1", 200)}, Homes: testHomes}
	if got := result(s); got != "a=/ t=T-1/ledger b=C-1/created" {
		t.Fatal(got)
	}
}

func TestInferOrchestratorWindow(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1), tieSpan("in", "", 100, 101), tied(tieSpan("m", "", 200, 210), "S-2", TieTask),
		tieSpan("after", "", 300, 301)},
		Actions: []Action{act("epic.created", "EPIC-AAA111", 50), {At: tieT0.Add(60 * time.Minute), Kind: "epic.item_added", Item: "S-2",
			ParentItem: "EPIC-AAA111"}}, Homes: testHomes}
	// The span before epic.created gets the created rule.
	if got := result(s); got != "a=EPIC-AAA111/created in=EPIC-AAA111/orchestrator m=S-2/task after=/" {
		t.Fatal(got)
	}
}

func TestInferCarryUnder30Minutes(t *testing.T) {
	s := Session{Spans: []AgentSpan{tied(tieSpan("t", "", 0, 1), "T-1", TieTask), tieSpan("a", "", 30, 31), tied(tieSpan("u", "", 60, 61), "U-1", TieTask)},
		Homes: testHomes}
	// The same gap on both sides: the span before wins.
	if got := result(s); got != "t=T-1/task a=T-1/carry u=U-1/task" {
		t.Fatal(got)
	}
	// A subagent with no tied span carries from the main lane.
	s.Spans = append(s.Spans, tieSpan("sub1", "x", 63, 64))
	if got := result(s); !strings.HasSuffix(got, "sub1=U-1/carry") {
		t.Fatal(got)
	}
}

func TestInferNoCarryAt30Minutes(t *testing.T) {
	s := Session{Spans: []AgentSpan{tied(tieSpan("t", "", 0, 1), "T-1", TieTask), tieSpan("a", "", 31, 32)}, Homes: testHomes}
	if got := result(s); got != "t=T-1/task a=/" {
		t.Fatal(got)
	}
}

func TestInferManualWinsAndUntieClears(t *testing.T) {
	s := Session{Spans: []AgentSpan{tieSpan("a", "", 0, 1), tieSpan("b", "", 100, 101), tieSpan("c", "sub", 100, 101),
		tied(tieSpan("d", "", 102, 103), "T-1", TieTask)},
		Manual: []Manual{{Item: "M-1"}, {Item: "M-2", Agent: AgentMain, Since: tieT0.Add(90 * time.Minute)}}, Homes: testHomes}
	if got := result(s); got != "a=M-1/manual b=M-2/manual c=M-1/manual d=T-1/task" {
		t.Fatal(got)
	}
	s.Spans[0] = tied(s.Spans[0], "M-1", TieManual)
	s.Manual = append(s.Manual, Manual{Untie: true, Until: tieT0.Add(50 * time.Minute)})
	if got := result(s); got != "a=/ b=M-2/manual c=M-1/manual d=T-1/task" {
		t.Fatal(got)
	}
}

func TestInferUntiesWhenTheSignalGoes(t *testing.T) {
	s := Session{Spans: []AgentSpan{tied(tieSpan("a", "", 0, 1), "A-1", TieAction)}, Homes: testHomes}
	c := Infer(s)
	if len(c) != 1 || c[0] != (Change{ID: "a"}) {
		t.Fatalf("%+v", c)
	}
}

func TestInferNumberInTheTaskName(t *testing.T) {
	h := homes{epics: map[string]string{"EPIC-1": "EPIC-1", "S-100": "EPIC-1", "S-101": "EPIC-1", "S-10": "EPIC-1", "S-300": "EPIC-2"},
		parents: map[string]string{"S-200": "S-199", "S-201": "S-199"}}
	cases := []struct {
		task, item string
		tie        SpanTie
		want       string
	}{
		{"101: move the code", "S-100", TieLedger, "S-101/task"},
		{"#101 part 2: move the code", "S-100", "", "S-101/task"},
		{"101 Cloud host", "EPIC-1", TieParent, "S-101/task"},
		{"200: the same parent", "S-201", TieSession, "S-200/task"},
		{"200: the parent itself", "S-199", TieLedger, "S-200/task"},
		{"300: a different epic", "S-100", TieLedger, "S-100/ledger"},
		{"999: no such ticket", "S-100", TieLedger, "S-100/ledger"},
		{"10 small faults", "S-100", TieLedger, "S-100/ledger"},
		{"Fix #101 of GitHub", "S-100", TieLedger, "S-100/ledger"},
		{"101-103 all parts", "S-100", TieLedger, "S-100/ledger"},
		{"101 and 102", "S-100", TieLedger, "S-100/ledger"},
		{"101: move the code", "S-100", TiePrompt, "S-100/prompt"},
		{"101: move the code", "S-100", TieTask, "S-100/task"},
	}
	for _, c := range cases {
		sp := tied(tieSpan("a", "sub", 0, 1), c.item, c.tie)
		sp.Project = "s"
		s := Session{Spans: []AgentSpan{sp}, Tasks: map[string]string{"sub": c.task}, Homes: h}
		if c.tie == TieParent { // the parent rule ties it again
			s.Spans = append(s.Spans, withWait(tied(tieSpan("w", "", 0, 9), c.item, TieTask), "sub"))
		}
		if got := strings.Fields(result(s))[0]; got != "a="+c.want {
			t.Errorf("%q on %s/%s: got %s, want %s", c.task, c.item, c.tie, got, c.want)
		}
	}
	manual := Session{Spans: []AgentSpan{tieSpan("a", "sub", 0, 1)}, Tasks: map[string]string{"sub": "101: move the code"},
		Manual: []Manual{{Item: "S-100"}}, Homes: h}
	if got := result(manual); got != "a=S-100/manual" {
		t.Error(got)
	}
}

func TestCommon(t *testing.T) {
	cases := []struct {
		items []string
		want  string
	}{
		{[]string{"S-1", "S-2"}, "EPIC-AAA111"},
		{[]string{"EPIC-AAA111", "S-3"}, "EPIC-AAA111"},
		{[]string{"P-1", "P-2"}, "P-1"},
		{[]string{"P-2", "Q-2"}, ""},
		{[]string{"S-1", "P-2"}, ""},
	}
	for _, c := range cases {
		if got := Common(c.items, testHomes); got != c.want {
			t.Errorf("%v: got %q, want %q", c.items, got, c.want)
		}
	}
	if Common([]string{"S-1"}, nil) != "" {
		t.Error("no homes")
	}
}
