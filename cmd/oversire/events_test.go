package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/config"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/items/{key}/events", "events ls")
	coverRoute("GET /v1/events/rows", "events ls")
}

func eventRow(seq int64, kind, item, actor, summary string) wire.Event {
	return wire.Event{Seq: seq, EventDraft: wire.EventDraft{ID: "t:" + kind, At: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Kind: kind, Item: item, Actor: actor, ActorType: wire.ActorAgent, Summary: summary}}
}

func TestEventsLsKinds(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got []string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+"?"+r.URL.RawQuery)
		writeJSON(w, wire.EventPage{Events: []wire.Event{eventRow(7, "git.commit", "X-1", "claude", "Made a commit"), eventRow(8, "turn.ended", "", "fritz", "Done")},
			Next: 8, Head: 20, More: true})
	}))
	if err := c.events(context.Background(), []string{"ls", "--kinds", "git.*,turn.ended", "--after", "5", "--limit", "2"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "/v1/events/rows?after=5&kinds=git.%2A%2Cturn.ended&limit=2" {
		t.Fatalf("%v", got)
	}
	for _, want := range []string{"2 rows, head 20", "git.commit  X-1  claude  Made a commit", "turn.ended  -", "Use --after 8."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	got = nil
	if err := c.events(context.Background(), []string{"ls", "--newest", "--before", "9"}); err != nil {
		t.Fatal(err)
	}
	if got[0] != "/v1/events/rows?before=9&newest=1" || !strings.Contains(out.String(), "Use --before 8.") {
		t.Fatalf("%v %s", got, out.String())
	}
	out.Reset()
	if err := c.events(context.Background(), []string{"ls", "--json"}); err != nil {
		t.Fatal(err)
	}
	var page wire.EventPage
	if err := json.Unmarshal(out.Bytes(), &page); err != nil || len(page.Events) != 2 || page.Head != 20 {
		t.Fatalf("%v %s", err, out.String())
	}
}

func TestEventsLsItemTree(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		writeJSON(w, wire.EventPage{Events: []wire.Event{eventRow(1, "item.viewed", "X-2", "fritz", "Viewed")}, Next: 1, Head: 1})
	}))
	if err := c.events(context.Background(), []string{"ls", "--item", "X-1", "--tree"}); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/items/X-1/events?tree=1" || !strings.Contains(out.String(), "item.viewed  X-2") {
		t.Fatalf("%s\n%s", got, out.String())
	}
}

func TestEventsListProjectAndSince(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		writeJSON(w, wire.EventPage{Events: []wire.Event{eventRow(9, "queue.picked", "SLING-3", "queue", "Queue started SLING-3")}, Next: 9, Head: 9})
	}))
	args := []string{"ls", "--kinds", "queue.picked", "--project", "sling", "--since", "2026-10-30T09:00:00Z", "--limit", "10"}
	if err := c.events(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/events/rows?kinds=queue.picked&limit=10&project=sling&since=2026-10-30T09%3A00%3A00Z" {
		t.Fatalf("%s", got)
	}
	if !strings.Contains(out.String(), "queue.picked  SLING-3") {
		t.Fatalf("%s", out.String())
	}
}

func TestEventsLsTrace(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path + "?" + r.URL.RawQuery
		writeJSON(w, wire.EventPage{Events: []wire.Event{eventRow(4, "item.viewed", "X-1", "fritz", "Viewed")}, Head: 9})
	}))
	if err := c.events(context.Background(), []string{"ls", "--trace", "a1b2c3", "--limit", "5"}); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/events/rows?limit=5&trace=a1b2c3" || !strings.Contains(out.String(), "item.viewed  X-1") {
		t.Fatalf("%s\n%s", got, out.String())
	}
}

func TestEventsLsUsage(t *testing.T) {
	cases := [][]string{nil, {"x"}, {"ls", "--tree"}, {"ls", "extra"}, {"ls", "--limit", "5000"}, {"ls", "--after", "-1"}, {"ls", "--before", "3"}, {"ls", "--newest", "--item", "X-1"},
		{"ls", "--since", "yesterday"}, {"ls", "--item", "X-1", "--project", "CAR"}, {"ls", "--item", "X-1", "--since", "2026-10-30T09:00:00Z"},
		{"ls", "--trace", "a1b2c3", "--item", "X-1"}, {"ls", "--trace", "a1b2c3", "--newest"}, {"ls", "--trace", "a1b2c3", "--after", "1"}}
	for _, args := range cases {
		c, _, _ := testCLI(t, "")
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("daemon call") }))
		var e *exitError
		if err := c.events(context.Background(), args); !errors.As(err, &e) || e.code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestEventsLsNoDaemon(t *testing.T) {
	c, _, _ := testCLI(t, "")
	fakeDaemon(t, c, http.NotFoundHandler())
	c.paths.SaveConfig(config.Config{Serve: &config.ServeConfig{Port: 1, Tailscale: new(bool)}})
	var e *exitError
	if err := c.events(context.Background(), []string{"ls"}); !errors.As(err, &e) || e.code != 3 {
		t.Fatalf("%v", err)
	}
}
