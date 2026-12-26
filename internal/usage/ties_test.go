package usage

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

var humanWho = event.Actor{Type: event.ActorHuman, Name: "fritz", Via: "cli", Machine: "mbp"}

// openTicking is open with a clock that moves 1 ms on each read, so that each tie row has its own id.
func openTicking(t *testing.T) *Store {
	t.Helper()
	var mu sync.Mutex
	now := storeT0.Add(time.Hour)
	return openClock(t, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	})
}

func lane(sp AgentSpan, session, subagent string) AgentSpan {
	sp.Session, sp.Subagent = session, subagent
	return sp
}

func tie(t *testing.T, s *Store, req AgentSpanTieRequest) AgentSpanTieResult {
	t.Helper()
	res, err := s.TieManual(context.Background(), req, humanWho)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// tieRows are the event rows that TieManual writes, oldest first.
func tieRows(t *testing.T, s *Store) []event.Row {
	t.Helper()
	page, err := s.log.Page(context.Background(), event.Query{WithItem: true, Kinds: []string{"item.time_tied", "item.time_untied"}})
	if err != nil {
		t.Fatal(err)
	}
	return page.Rows
}

func TestTieManualTiesTheWindow(t *testing.T) {
	s := openTicking(t)
	// The gaps are over usage.Gap, so the carry rule ties nothing.
	addSpans(t, s, untiedSpan("claude:a", 0, time.Minute), untiedSpan("claude:b", 60*time.Minute, 61*time.Minute),
		lane(untiedSpan("claude:c", 60*time.Minute, 61*time.Minute), "s1", "x1"), untiedSpan("claude:d", 120*time.Minute, 121*time.Minute))
	seed(t, s, urow("claude:a", storeT0.Add(30*time.Second)), urow("claude:b", storeT0.Add(60*time.Minute+30*time.Second)))
	res := tie(t, s, AgentSpanTieRequest{Item: "oversire-900", Session: "s1", Agent: AgentMain, Since: storeT0.Add(50 * time.Minute),
		Until: storeT0.Add(70 * time.Minute)})
	if res != (AgentSpanTieResult{Item: "OVERSIRE-900", Session: "s1", Spans: 1, Usage: 1}) {
		t.Fatalf("%+v", res)
	}
	if sp := spanByID(t, s, "claude:b"); sp.Item != "OVERSIRE-900" || sp.Tie != TieManual || sp.Project != "oversire" {
		t.Fatalf("%+v", sp)
	}
	for _, id := range []string{"claude:a", "claude:d"} {
		if sp := spanByID(t, s, id); sp.Item != "" {
			t.Fatalf("%s: %+v", id, sp)
		}
	}
	// The subagent is not in the window of the main agent. The carry rule can still tie it.
	if sp := spanByID(t, s, "claude:c"); sp.Tie == TieManual {
		t.Fatalf("%+v", sp)
	}
	if u := usageByID(t, s, "claude:b"); u.Item != "OVERSIRE-900" || u.Tie != TieManual {
		t.Fatalf("%+v", u)
	}
	if u := usageByID(t, s, "claude:a"); u.Item != "" {
		t.Fatalf("%+v", u)
	}
}

func TestTieManualKeepsExactTies(t *testing.T) {
	s := openTicking(t)
	exact := srow("claude:e", 0, time.Minute)
	exact.Tie = TieTask
	addSpans(t, s, exact, untiedSpan("claude:u", 2*time.Minute, 3*time.Minute))
	if res := tie(t, s, AgentSpanTieRequest{Item: "OVERSIRE-900", Session: "s1"}); res.Spans != 1 {
		t.Fatalf("%+v", res)
	}
	if sp := spanByID(t, s, "claude:e"); sp.Item != "OVERSIRE-859" || sp.Tie != TieTask {
		t.Fatalf("%+v", sp)
	}
	if sp := spanByID(t, s, "claude:u"); sp.Item != "OVERSIRE-900" || sp.Tie != TieManual {
		t.Fatalf("%+v", sp)
	}
}

func TestTieManualStaysAfterRetie(t *testing.T) {
	s, ctx := openTicking(t), context.Background()
	addSpans(t, s, untiedSpan("claude:a", 0, time.Minute))
	tie(t, s, AgentSpanTieRequest{Item: "OVERSIRE-900", Session: "s1"})
	appendRows(t, s, agentRow("t:1", "item.created", "OVERSIRE-901", "s1", storeT0.Add(2*time.Minute)))
	if _, err := s.Retie(ctx, []string{"s1"}); err != nil {
		t.Fatal(err)
	}
	if sp := spanByID(t, s, "claude:a"); sp.Item != "OVERSIRE-900" || sp.Tie != TieManual {
		t.Fatalf("%+v", sp)
	}
}

func TestUntieGivesTheTimeBackToTheRules(t *testing.T) {
	s := openTicking(t)
	addSpans(t, s, untiedSpan("claude:a", 0, time.Minute))
	seed(t, s, urow("claude:a", storeT0.Add(30*time.Second)))
	appendRows(t, s, agentRow("t:1", "comment.created", "OVERSIRE-901", "s1", storeT0.Add(2*time.Minute)))
	tie(t, s, AgentSpanTieRequest{Item: "OVERSIRE-900", Session: "s1"})
	res := tie(t, s, AgentSpanTieRequest{Session: "s1", Untie: true})
	if res != (AgentSpanTieResult{Item: "OVERSIRE-900", Session: "s1", Spans: 1, Usage: 1}) {
		t.Fatalf("%+v", res)
	}
	if sp := spanByID(t, s, "claude:a"); sp.Item != "OVERSIRE-901" || sp.Tie != TieAction {
		t.Fatalf("%+v", sp)
	}
	if u := usageByID(t, s, "claude:a"); u.Item != "OVERSIRE-901" || u.Tie != TieAction {
		t.Fatalf("%+v", u)
	}
}

func TestTieManualSessionPrefix(t *testing.T) {
	s := openTicking(t)
	addSpans(t, s, lane(untiedSpan("claude:a", 0, time.Minute), "abcdefgh-1111", ""),
		lane(untiedSpan("claude:b", 0, time.Minute), "abcdefgh-2222", ""),
		lane(untiedSpan("claude:c", 0, time.Minute), "9e4b2d61-0a7c", ""))
	if res := tie(t, s, AgentSpanTieRequest{Item: "OVERSIRE-1", Session: "9e4b2d61"}); res.Session != "9e4b2d61-0a7c" || res.Spans != 1 {
		t.Fatalf("%+v", res)
	}
	if res := tie(t, s, AgentSpanTieRequest{Item: "OVERSIRE-1", Session: "abcdefgh-2222"}); res.Session != "abcdefgh-2222" {
		t.Fatalf("%+v", res)
	}
	for _, id := range []string{"abcdefgh", "9e4b"} {
		if _, err := s.TieManual(context.Background(), AgentSpanTieRequest{Item: "OVERSIRE-1", Session: id}, humanWho); !errors.Is(err, ErrBadTie) {
			t.Errorf("%s: %v", id, err)
		}
	}
}

func TestTieManualRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	s := openTicking(t)
	addSpans(t, s, untiedSpan("claude:a", 0, time.Minute))
	cases := []struct {
		name string
		req  AgentSpanTieRequest
		want error
	}{
		{"no session", AgentSpanTieRequest{Item: "OVERSIRE-1"}, ErrBadTie},
		{"no key", AgentSpanTieRequest{Session: "s1"}, ErrBadTie},
		{"bad key", AgentSpanTieRequest{Item: "not a key", Session: "s1"}, ErrBadTie},
		{"key with untie", AgentSpanTieRequest{Item: "OVERSIRE-1", Session: "s1", Untie: true}, ErrBadTie},
		{"since not before until", AgentSpanTieRequest{Item: "OVERSIRE-1", Session: "s1", Since: storeT0, Until: storeT0}, ErrBadTie},
		{"unknown session", AgentSpanTieRequest{Item: "OVERSIRE-1", Session: "s9"}, ErrNoSession},
		{"unknown agent", AgentSpanTieRequest{Item: "OVERSIRE-1", Session: "s1", Agent: "x9"}, ErrNoSession},
	}
	for _, c := range cases {
		if _, err := s.TieManual(ctx, c.req, humanWho); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if rows := tieRows(t, s); len(rows) != 0 {
		t.Fatalf("a refused tie wrote %d rows", len(rows))
	}

	old := openClock(t, func() time.Time { return storeT0.Add(Keep + time.Hour) })
	addSpans(t, old, untiedSpan("claude:a", 0, time.Minute))
	if _, err := old.TieManual(ctx, AgentSpanTieRequest{Item: "OVERSIRE-1", Session: "s1"}, humanWho); !errors.Is(err, ErrBadTie) {
		t.Fatalf("old session: %v", err)
	}
}

func TestTieManualWritesTheEvent(t *testing.T) {
	s, ctx := openTicking(t), context.Background()
	addSpans(t, s, untiedSpan("claude:a", 0, time.Minute))
	since := storeT0.Add(-time.Minute)
	tie(t, s, AgentSpanTieRequest{Item: "OVERSIRE-900", Session: "s1", Agent: AgentMain, Since: since})
	agent := event.Actor{Type: event.ActorAgent, Name: "claude/s2", Via: "cli", Machine: "mbp"}
	if _, err := s.TieManual(ctx, AgentSpanTieRequest{Session: "s1", Untie: true}, agent); err != nil {
		t.Fatal(err)
	}
	rows := tieRows(t, s)
	if len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	tied, untied := rows[0], rows[1]
	if tied.Kind != "item.time_tied" || tied.Item != "OVERSIRE-900" || tied.Project != "oversire" || tied.Actor.Type != event.ActorHuman ||
		tied.Actor.Name != "fritz" || tied.Actor.Via != "cli" || tied.Machine != "mbp" || tied.Summary != "session s1 to OVERSIRE-900" ||
		tied.ID != "tie:s1:"+strconv.FormatInt(tied.At.UnixMilli(), 10) {
		t.Fatalf("%+v", tied)
	}
	var p map[string]any
	if err := json.Unmarshal(tied.Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p["session"] != "s1" || p["agent"] != "main" || p["since"] != since.Format(time.RFC3339Nano) || p["until"] != nil ||
		p["spans"] != 1.0 || p["usage"] != 0.0 {
		t.Fatalf("%s", tied.Payload)
	}
	if untied.Kind != "item.time_untied" || untied.Item != "OVERSIRE-900" || untied.Actor.Type != event.ActorAgent || untied.Actor.Name != "claude/s2" ||
		untied.Summary != "session s1 from OVERSIRE-900" {
		t.Fatalf("%+v", untied)
	}
}

func TestUntiedListsTheLargestSessions(t *testing.T) {
	s := open(t)
	parent := lane(untiedSpan("claude:p", 0, 4*time.Minute), "s1", "")
	child := lane(srow("claude:k", time.Minute, 3*time.Minute), "s1", "") // tied: it takes 2 minutes of the parent
	addSpans(t, s, parent, child,
		lane(untiedSpan("claude:q", 0, 5*time.Minute), "s2", ""),
		lane(untiedSpan("claude:r", -48*time.Hour, -47*time.Hour), "s3", ""))
	f, _ := ParseUntiedQuery(url.Values{"days": {"1"}}, s.clock())
	page, err := s.Untied(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Sessions) != 2 || page.Sessions[0].Session != "s2" || page.Sessions[1].Session != "s1" || page.ActiveMs != 7*60_000 {
		t.Fatalf("%+v", page)
	}
	s1 := page.Sessions[1]
	if s1.ActiveMs != 2*60_000 || s1.Time.Machine != 2*60_000 || s1.Spans != 1 || s1.Agents != 1 || s1.Machine != "mbp" ||
		s1.Harness != "claude" || !s1.First.Equal(storeT0) || !s1.Last.Equal(storeT0.Add(4*time.Minute)) {
		t.Fatalf("%+v", s1)
	}
	f.Limit = 1
	if page, _ = s.Untied(context.Background(), f); len(page.Sessions) != 1 || page.ActiveMs != 7*60_000 {
		t.Fatalf("limit: %+v", page)
	}
	f, _ = ParseUntiedQuery(url.Values{"days": {"3"}}, s.clock())
	if page, _ = s.Untied(context.Background(), f); len(page.Sessions) != 3 {
		t.Fatalf("days 3: %+v", page)
	}
}

func TestUntiedProjectFilter(t *testing.T) {
	s := open(t)
	withRepo := func(sp AgentSpan, repo string) AgentSpan { sp.Repo = repo; return sp }
	addSpans(t, s,
		lane(srow("claude:t1", 0, time.Minute), "s1", ""), // tied to OVERSIRE-859
		lane(untiedSpan("claude:u1", 2*time.Minute, 3*time.Minute), "s1", ""),
		withRepo(lane(untiedSpan("claude:u2", 0, time.Minute), "s2", ""), "sling"),
		lane(untiedSpan("claude:u3", 0, time.Minute), "s3", ""),
		withRepo(lane(func() AgentSpan { r := srow("claude:t4", 0, time.Minute); r.Item = "SLING-5"; return r }(), "s4", ""), "sling"))
	sessions := func(v url.Values) []string {
		f, err := ParseUntiedQuery(v, s.clock())
		if err != nil {
			t.Fatal(err)
		}
		page, err := s.Untied(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range page.Sessions {
			out = append(out, r.Session)
		}
		return out
	}
	if got := sessions(url.Values{"project": {"OverSire"}}); len(got) != 1 || got[0] != "s1" {
		t.Fatalf("oversire: %v", got)
	}
	if got := sessions(url.Values{"project": {"sling"}}); len(got) != 1 || got[0] != "s2" {
		t.Fatalf("sling: %v", got)
	}
	if got := sessions(url.Values{"repo": {"sling"}}); len(got) != 1 || got[0] != "s2" {
		t.Fatalf("repo: %v", got)
	}
	if got := sessions(url.Values{}); len(got) != 3 {
		t.Fatalf("all: %v", got)
	}
}

func TestParseUntiedQuery(t *testing.T) {
	now := storeT0
	f, err := ParseUntiedQuery(url.Values{}, now)
	if err != nil || f.Limit != 20 || !f.Since.Equal(now.AddDate(0, 0, -30)) || f.Project != "" {
		t.Fatalf("%+v %v", f, err)
	}
	f, err = ParseUntiedQuery(url.Values{"project": {" Sling "}, "repo": {"cli"}, "days": {"365"}, "limit": {"200"}}, now)
	if err != nil || f.Project != "sling" || f.Repo != "cli" || f.Limit != 200 || !f.Since.Equal(now.AddDate(0, 0, -365)) {
		t.Fatalf("%+v %v", f, err)
	}
	for _, v := range []url.Values{{"days": {"0"}}, {"days": {"366"}}, {"days": {"x"}}, {"limit": {"0"}}, {"limit": {"201"}}} {
		if _, err := ParseUntiedQuery(v, now); !errors.Is(err, ErrBadTie) {
			t.Errorf("%v: %v", v, err)
		}
	}
}
