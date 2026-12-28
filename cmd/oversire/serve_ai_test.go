package main

import (
	"context"
	"testing"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
)

// The cost of a call with the AI key makes one usage row for each reply.
func TestAISpendRow(t *testing.T) {
	rows := usagetest.Open(t, time.Now)
	spend := aiSpend{rows: rows, machine: func() string { return "mbp" }}
	in := ai.Spend{ID: "api-key:r9", Harness: "api-key", Session: "ai-jobs", Model: "m-1", Item: "ACME-1", At: time.Now(),
		Input: 6, Output: 3, CacheRead: 4}
	for range 2 {
		if err := spend.AddSpend(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	page, err := rows.Usage().UsageTail(context.Background(), 0, 10)
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	r := page.Rows[0]
	if r.ID != "api-key:r9" || r.Harness != "api-key" || r.Session != "ai-jobs" || r.Phase != usage.UsageOther || r.Model != "m-1" || r.Item != "ACME-1" ||
		r.Machine != "mbp" || r.Tokens != (usage.TokenCounts{Input: 6, Output: 3, CacheRead: 4}) {
		t.Fatalf("%+v", r)
	}
}
