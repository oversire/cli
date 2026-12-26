package agentaccount

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oversire/cli/internal/agent"

	"github.com/oversire/cli/server"
)

func TestTakeHomeCopiesAcksAndLevels(t *testing.T) {
	old := agent.AgentAccountsPage{
		Accounts: []agent.AgentAccount{},
		Acks: []agent.AgentAccountAck{{
			Account: "codex-4b8d0e6f1a2c9e7d5b31", Window: "weekly", Level: agent.AgentLevelHigh, By: "Sam Lee", At: t0,
		}},
		Levels: agent.AgentLimitLevels{WarnAt: 60, HighAt: 85},
		Home:   "mbp",
	}
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/agent-accounts" {
			http.NotFound(w, r)
			return
		}
		server.WriteJSON(w, http.StatusOK, old)
	}))
	defer srv.Close()

	tl := newTestLedger(t)
	records, offline, err := tl.TakeHome(context.Background(), srv.URL, "tok")
	if err != nil || offline || records != 2 || auth != "Bearer tok" {
		t.Fatalf("records %d, offline %v, err %v, auth %q", records, offline, err, auth)
	}
	page := tl.Page()
	if page.Levels != old.Levels || len(page.Acks) != 1 || page.Acks[0].Account != old.Acks[0].Account {
		t.Fatalf("page %+v", page)
	}
	// The ack of an account that is not reported yet stays until its member reports.
	tl.merge(self)
	if len(tl.Page().Acks) != 1 {
		t.Fatal("the taken ack is gone")
	}
	if records, _, _ := tl.TakeHome(context.Background(), srv.URL, "tok"); records != 0 {
		t.Fatalf("a second take: %d records", records)
	}
}

func TestTakeHomeOffline(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	base := srv.URL
	srv.Close()
	tl := newTestLedger(t)
	records, offline, err := tl.TakeHome(context.Background(), base, "tok")
	if err != nil || !offline || records != 0 {
		t.Fatalf("records %d, offline %v, err %v", records, offline, err)
	}
}
