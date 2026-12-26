package bigtimer_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

// brief drops the id and the time of each event.
func brief(t *testing.T, page vendors.EventPage) []string {
	out := []string{}
	for _, e := range events(t, page) {
		out = append(out, strings.Join(strings.Fields(e)[:3], " "))
	}
	return out
}

func TestPoll(t *testing.T) {
	ctx := context.Background()
	// Each row has an issue ACME-1, an epic ACME-2 and an issue BETA-1 before the baseline.
	type world struct {
		*server
		a                  *adapterType
		issue, epic, other string
	}
	answer := func(status int, v any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { reply(w, status, v) }
	}
	for _, c := range []struct {
		name     string
		since    vendors.Cursor // "": the baseline of the row
		learn    bool           // the adapter reads the issues and the epics first
		act      func(w world)
		want     []string
		baseline bool
	}{
		{name: "nothing", want: []string{}},
		{name: "empty cursor", since: "-", baseline: true, want: []string{}},
		{name: "bad cursor", since: "abc", baseline: true, want: []string{}},
		{name: "expired cursor", since: "5", baseline: true, want: []string{}, act: func(w world) {
			w.fixed["GET /v1/changes"] = func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("since") == "5" {
					problem(rw, 410, "cursor_expired", "Too old.")
					return
				}
				reply(rw, 200, obj{"changes": []obj{}, "head": 90})
			}
		}},
		{name: "create", act: func(w world) { w.add("p1", "made", nil) }, want: []string{"item created ACME-3"}},
		{name: "update", act: func(w world) { w.change(w.find(w.issue), obj{"title": "n"}) }, want: []string{"item updated ACME-1"}},
		{name: "known delete", learn: true, act: func(w world) { w.remove(w.issue) }, want: []string{"item deleted ACME-1"}},
		{name: "unknown delete", baseline: true, act: func(w world) { w.remove(w.issue) }, want: []string{}},
		{name: "epic", act: func(w world) { w.change(w.find(w.epic), obj{"title": "n"}) }, want: []string{"epic updated ACME-2"}},
		{name: "comment", act: func(w world) { w.comment(w.issue, "hi") }, want: []string{"comment created ACME-1"}},
		{name: "comment on an epic", act: func(w world) { w.comment(w.epic, "hi") }, want: []string{"epic created ACME-2"}},
		{name: "delete of a comment", act: func(w world) { w.remove(w.comment(w.issue, "hi")) }, want: []string{}},
		{name: "delete of a known comment", learn: true, act: func(w world) {
			c := w.comment(w.issue, "hi")
			_, _ = w.a.Comments(ctx, w.ref(w.issue))
			w.remove(c)
		}, want: []string{"comment deleted ACME-1"}},
		{name: "delete of an epic", learn: true, act: func(w world) { w.remove(w.epic) }, want: []string{"epic deleted ACME-2"}},
		{name: "link", act: func(w world) { w.link("blocks", w.issue, w.other) }, want: []string{"item updated ACME-1", "item updated BETA-1"}},
		{name: "link with an epic", act: func(w world) { w.link("relates", w.epic, w.other) }, want: []string{"item updated BETA-1"}},
		{name: "delete of an unknown link", act: func(w world) { w.remove(w.link("blocks", w.issue, w.other)) }, want: []string{}},
		{name: "comment of a gone issue", want: []string{}, act: func(w world) {
			w.fixed["GET /v1/changes"] = answer(200, obj{"changes": []obj{{"entity": "issue_comment", "op": "upsert",
				"record": obj{"uuid": "c1", "version": 1, "issue_uuid": "gone"}}}})
		}},
		{name: "unknown project", want: []string{}, act: func(w world) {
			w.add("p9", "one", nil)
			w.add("p9", "two", nil)
		}},
		{name: "a repeated row", want: []string{"item updated ACME-3"}, act: func(w world) {
			row := obj{"entity": "issue", "op": "upsert", "record": obj{"uuid": "r", "version": 2, "project_uuid": "p1", "number": 3}}
			w.fixed["GET /v1/changes"] = func(rw http.ResponseWriter, r *http.Request) {
				since, _ := strconv.Atoi(r.URL.Query().Get("since"))
				reply(rw, 200, obj{"changes": []obj{row}, "next": since + 1, "more": since < 1000})
			}
		}, since: "999"},
		{name: "more than 20 pages", baseline: true, want: []string{}, act: func(w world) {
			w.fixed["GET /v1/changes"] = answer(200, obj{"changes": []obj{}, "next": 1, "more": true, "head": 77})
		}},
	} {
		w := world{server: newServer(t)}
		w.issue = w.add("p1", "issue", nil)
		w.epic = w.add("p1", "epic", obj{"kind": "epic"})
		w.other = w.add("p2", "other", nil)
		a := adapter(t, w.URL, token, &clock{})
		w.a = a
		first, err := a.Poll(ctx, "")
		if err != nil || !first.Baseline || len(first.Events) != 0 {
			t.Fatal(c.name, first, err)
		}
		if c.learn {
			_, _ = a.Index(ctx, w.project("p1"))
			_, _ = a.Epics(ctx, w.project("p1"))
		}
		if c.act != nil {
			c.act(w)
		}
		since := c.since
		switch since {
		case "":
			since = first.Cursor
		case "-":
			since = ""
		}
		w.calls()
		page, err := a.Poll(ctx, since)
		if err != nil {
			t.Error(c.name, err)
			continue
		}
		if got := brief(t, page); !slices.Equal(got, c.want) || page.Baseline != c.baseline || page.Cursor == "" {
			t.Errorf("%s: %v baseline=%v cursor=%q", c.name, got, page.Baseline, page.Cursor)
		}
		calls := strings.Join(w.calls(), "\n")
		switch c.name {
		case "unknown project":
			if n := strings.Count(calls, "/v1/projects"); n != 1 {
				t.Error(c.name, "read the projects", n, "times")
			}
		case "more than 20 pages":
			if n := strings.Count(calls, "/v1/changes"); n != 20 || page.Cursor != "77" {
				t.Error(c.name, n, page.Cursor)
			}
		}
		again, err := a.Poll(ctx, since)
		if err != nil || !slices.Equal(events(t, again), events(t, page)) {
			t.Errorf("%s: the same cursor gave %v %v", c.name, events(t, again), err)
		}
	}

	s := newServer(t)
	a := adapter(t, s.URL, token, &clock{})
	first, _ := a.Poll(ctx, "")
	for range 1200 {
		s.add("p1", "x", nil)
	}
	s.calls()
	page, err := a.Poll(ctx, first.Cursor)
	if n := strings.Count(strings.Join(s.calls(), "\n"), "/v1/changes"); err != nil || len(page.Events) != 1200 || n != 3 {
		t.Error("1200 changes:", len(page.Events), n, err)
	}
	s.fixed["GET /v1/changes"] = func(w http.ResponseWriter, _ *http.Request) { problem(w, 500, "boom", "Down.") }
	if _, err := a.Poll(ctx, page.Cursor); vendors.Code(err) != "boom" {
		t.Error("a failed page:", err)
	}
}

func TestPollLinkMovesActivity(t *testing.T) {
	ctx, s := context.Background(), newServer(t)
	one, two := s.add("p1", "one", nil), s.add("p1", "two", nil)
	s.add("p1", "three", nil)
	a := adapter(t, s.URL, token, &clock{})
	p := s.project("p1")
	first, _ := a.Poll(ctx, "")
	before, err := a.Items(ctx, p, time.Time{}, 10)
	if err != nil || titles(before) != "three two one" {
		t.Fatal(titles(before), err)
	}
	s.link("blocks", one, two)
	if _, err := a.Poll(ctx, first.Cursor); err != nil {
		t.Fatal(err)
	}
	after, err := a.Items(ctx, p, time.Time{}, 10)
	if err != nil || after[2].Title != "three" {
		t.Fatal(titles(after), err)
	}
	for _, id := range []string{one, two} {
		was, _ := find(before, id)
		now, _ := find(after, id)
		if !now.ActivityAt.After(was.ActivityAt) || !now.UpdatedAt.Equal(was.UpdatedAt) {
			t.Error(now.Title, now.ActivityAt, now.UpdatedAt)
		}
	}
}
