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
	c := TokenCounts{1, 2, 3, 4, 5, 6}
	if got := c.Total(); got != 15 {
		t.Fatalf("total %d, want 15", got)
	}
	var sum TokenCounts
	sum.Add(c)
	sum.Add(c)
	if sum != (TokenCounts{2, 4, 6, 8, 10, 12}) {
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
