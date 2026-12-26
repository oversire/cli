package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/items/{key}/catch-up", "item catch-up")
	coverRoute("POST /v1/items/{key}/catch-up/recap", "item catch-up")
	coverRoute("POST /v1/items/{key}/catch-up/confirm", "item confirm")
	coverRoute("POST /v1/items/{key}/seen", "item seen")
}

func TestItemCatchUp(t *testing.T) {
	c, out, _ := testCLI(t, "")
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var calls []string
	fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		webserver.WriteJSON(w, http.StatusOK, wire.CatchUp{
			Now:    &wire.CatchNow{Mark: wire.CatchYours, Key: "A-2", Text: "Your turn: 2: code review · not merged", Since: at},
			Board:  []wire.CatchRow{{Key: "A-2", Title: "Docs", Mark: wire.CatchYours, Note: "code review · not merged"}},
			Since:  &at,
			Lines:  []wire.CatchLine{{Mark: wire.CatchFailed, Text: "2: CI failed"}},
			Recap:  &wire.CatchRecap{Lines: []wire.CatchLine{{Mark: wire.CatchNote, Text: "The agent fixed it."}}},
			Status: &wire.CatchStatus{State: "blocked", Headline: "A check waits.", Steps: []wire.CatchStep{{Text: "Open the app."}}},
			Pending: []wire.CatchPending{{Kind: wire.CatchPendingReview, Text: "Review 2, code review."},
				{Kind: wire.CatchPendingChoice, ID: "abc", Text: "SQLite."}},
		})
	}))
	for _, tc := range []struct{ args, call, want string }{
		{"item catch-up a-1", "GET /v1/items/A-1/catch-up", "The agent fixed it."},
		{"item catch-up 1 --project A --recap", "POST /v1/items/A-1/catch-up/recap", "Agent choice not confirmed [abc]: SQLite."},
		{"item catch-up A-1 --json", "GET /v1/items/A-1/catch-up", `"headline": "A check waits."`},
		{"item confirm A-1 abc", "POST /v1/items/A-1/catch-up/confirm", "Confirmed the choice of A-1."},
		{"item seen A-1", "POST /v1/items/A-1/seen", "Marked A-1 as seen."},
	} {
		out.Reset()
		calls = nil
		if err := c.dispatch(context.Background(), strings.Fields(tc.args)); err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if len(calls) != 1 || calls[0] != tc.call || !strings.Contains(out.String(), tc.want) {
			t.Fatalf("%s: calls %v\n%s", tc.args, calls, out)
		}
	}
	if err := c.dispatch(context.Background(), []string{"item", "confirm", "A-1"}); err == nil {
		t.Fatal("confirm with no id ran")
	}
}
