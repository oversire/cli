package wire

import "testing"

func TestTokenUsageFixtures(t *testing.T) {
	roundTrip[TokenUsage](t, "token-usage")
	roundTrip[TokenUsageAppend](t, "token-usage-append")
	roundTrip[TokenUsageAppendResult](t, "token-usage-append-result")
	roundTrip[TokenUsageRowsPage](t, "token-usage-rows-page")
	roundTrip[TokenUsagePage](t, "token-usage-page")
}

func TestTokenCountsTotal(t *testing.T) {
	c := TokenCounts{Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5, Reasoning: 6}
	if got := c.Total(); got != 15 {
		t.Fatalf("total %d, want 15", got)
	}
	var sum TokenCounts
	sum.Add(c)
	sum.Add(c)
	if sum != (TokenCounts{Input: 2, Output: 4, CacheRead: 6, CacheWrite5m: 8, CacheWrite1h: 10, Reasoning: 12}) {
		t.Fatalf("sum %+v", sum)
	}
	if c.IsZero() || !(TokenCounts{}).IsZero() {
		t.Fatal("IsZero")
	}
}

func TestUsagePhaseKeepsAnUnknownValue(t *testing.T) {
	var u TokenUsage
	data := []byte(`{"id":"claude:m","at":"2026-12-13T14:02:31Z","machine":"mini","harness":"claude","model":"m","session":"s","phase":"triage","tokens":{"input":0,"output":0,"cacheRead":0,"cacheWrite5m":0,"cacheWrite1h":0,"reasoning":0}}`)
	if err := Decode(data, &u); err != nil {
		t.Fatal(err)
	}
	if u.Phase != "triage" {
		t.Fatal(u.Phase)
	}
}
