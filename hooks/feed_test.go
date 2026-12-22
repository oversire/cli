package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// feeder is a harness that asks and feeds. Claude and OpenCode implement it.
type feeder interface {
	Asks(event string) bool
	Feeds(event string) (feeds, confirms bool)
	Feed(event string, it FeedItem, harnessSession string) wire.HookAnswer
}

func TestFeed(t *testing.T) {
	it := FeedItem{Batch: "b7", Text: "Feedback b7"}
	for _, tc := range []struct {
		name, event           string
		h                     feeder
		asks, feeds, confirms bool
		want                  wire.HookAnswer
	}{
		{"claude stop", "Stop", Claude{}, true, true, false, wire.HookAnswer{Decision: "block", Reason: "Feedback b7"}},
		{"claude prompt", "UserPromptSubmit", Claude{}, true, true, false,
			wire.HookAnswer{HookSpecificOutput: &wire.HookOutput{HookEventName: "UserPromptSubmit", AdditionalContext: "Feedback b7"}}},
		{"claude other", "Notification", Claude{}, false, false, false, wire.HookAnswer{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.h.Asks(tc.event); got != tc.asks {
				t.Errorf("Asks: %v", got)
			}
			feeds, confirms := tc.h.Feeds(tc.event)
			if feeds != tc.feeds || confirms != tc.confirms {
				t.Errorf("Feeds: %v %v", feeds, confirms)
			}
			if tc.feeds {
				if got := tc.h.Feed(tc.event, it, "ses_1"); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("Feed: %+v", got)
				}
			}
		})
	}
}

func TestHookAsk(t *testing.T) {
	for _, tc := range []struct {
		name, file, answer string
		status              int
		spooled             bool
	}{
		{"block", "Stop", `{"decision":"block","reason":"Feedback b7 on onboarding-flow."}`, http.StatusOK, false},
		{"context", "UserPromptSubmit", `{"hookSpecificOutput":{"hookEventName":"UserPromptSubmit","additionalContext":"Feedback b7."}}`, http.StatusOK, false},
		{"4xx", "Stop", `{"error":"bad hook call"}`, http.StatusBadRequest, false},
		{"5xx", "Stop", `{"error":"down"}`, http.StatusInternalServerError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got server.HookCall
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&got)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			spool := filepath.Join(t.TempDir(), "hooks.jsonl")
			h := NewHook(srv.URL, spool)
			h.Getenv = func(string) string { return "" }
			var out bytes.Buffer
			h.Run(context.Background(), "claude", bytes.NewReader(read(t, "payloads/claude/"+tc.file+".json")), &out)
			want := "{}\n"
			if tc.status == http.StatusOK {
				want = tc.answer + "\n"
			}
			if out.String() != want {
				t.Fatalf("stdout %q, want %q", out.String(), want)
			}
			if _, err := os.Stat(spool); (err == nil) != tc.spooled {
				t.Fatalf("spool: %v", err)
			}
			if readPayload(got.Payload).HookEventName != tc.file {
				t.Fatalf("posted %+v", got)
			}
		})
	}
}
