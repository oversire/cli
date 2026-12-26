package prices

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/oversire/cli/internal/usage"
)

func berlin(t *testing.T) *time.Location {
	t.Helper()
	z, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func day(s string, z *time.Location) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, z)
	if err != nil {
		panic(err)
	}
	return t
}

func row(model, from string, in float64) usage.RateRow {
	return usage.RateRow{Model: model, ValidFrom: from, Input: in, Output: in * 5, Write5m: in * 1.25, Write1h: in * 2, CacheRead: in / 10}
}

func card(t *testing.T, rows ...usage.RateRow) *Card {
	t.Helper()
	c, err := NewCard(usage.RateCard{ID: "test", Name: "Test", Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func near(t *testing.T, name string, got, want, eps float64) {
	t.Helper()
	if d := got - want; d > eps || d < -eps {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestCardRowExactBeforeNormal(t *testing.T) {
	c := card(t, row("claude-opus-5-5-20261101", "2026-10-01", 3), row("claude-opus-5-5", "2026-11-01", 4))
	d := day("2026-12-01 10:00", time.UTC)
	if r, ok := c.Row("claude-opus-5-5-20261101", d); !ok || r.Input != 3 {
		t.Errorf("exact: %+v %v", r, ok)
	}
	if r, ok := c.Row("claude-opus-5-5-20260101", d); !ok || r.Input != 4 {
		t.Errorf("normal: %+v %v", r, ok)
	}
}

func TestCardRowAliases(t *testing.T) {
	c := card(t, row("claude-opus-5-5", "2026-11-01", 4))
	d := day("2026-12-01 10:00", time.UTC)
	for _, m := range []string{"claude-opus-5-5[1m]", "us.anthropic.claude-opus-5-5-20261101-v1:0", "anthropic/claude-opus-5-5"} {
		if r, ok := c.Row(m, d); !ok || r.Input != 4 {
			t.Errorf("%s: %+v %v", m, r, ok)
		}
	}
	if _, ok := c.Row("claude-opus-5", d); ok {
		t.Error("a prefix must not match")
	}
}

func TestCardRowValidFrom(t *testing.T) {
	z := berlin(t)
	c := card(t, row("claude-opus-5-5", "2026-11-01", 4), row("claude-opus-5-5", "2026-12-10", 3))
	for at, want := range map[string]float64{"2026-12-09 23:00": 4, "2026-12-10 00:00": 3, "2026-10-01 12:00": 4} {
		if r, _ := c.Row("claude-opus-5-5", day(at, z)); r.Input != want {
			t.Errorf("%s: input %v, want %v", at, r.Input, want)
		}
	}
}

func TestListValueKinds(t *testing.T) {
	c := card(t, usage.RateRow{Model: "claude-opus-5-5", ValidFrom: "2026-11-01", Input: 4, Output: 20, Write5m: 5, Write1h: 8, CacheRead: 0.2})
	m := int64(1_000_000)
	p, ok := c.List("claude-opus-5-5", time.Now(), usage.TokenCounts{Input: m, Output: m, CacheRead: m, CacheWrite5m: m, CacheWrite1h: m, Reasoning: m})
	if !ok {
		t.Fatal("no row")
	}
	near(t, "sum", p.Sum(), 37.2, 1e-9)
	if _, ok := c.List("gpt-5.5", time.Now(), usage.TokenCounts{}); ok {
		t.Error("gpt-5.5 has a row")
	}
}

func TestKindWeightsCacheWrites(t *testing.T) {
	c := card(t, usage.RateRow{Model: "claude-sonnet-5-5", ValidFrom: "2026-11-01", Input: 2})
	c.card.BaseModel = "claude-sonnet-5-5"
	m := int64(1_000_000)
	w, listed := c.Weighed("gpt-5.5", time.Now(), usage.TokenCounts{CacheWrite5m: m, CacheWrite1h: m})
	if listed {
		t.Error("listed")
	}
	near(t, "weighed", w, 6.5, 1e-9)
}

func TestBuiltInCardMatchesFixture(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "fixtures", "rate-card", "anthropic-api.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want usage.RateCard
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	want.UpdatedAt = time.Time{}
	got, _ := json.Marshal(AnthropicAPI())
	exp, _ := json.Marshal(want)
	if string(got) != string(exp) {
		t.Errorf("built-in card differs from the fixture:\n%s\n%s", got, exp)
	}
	if err := AnthropicAPI().Check(); err != nil {
		t.Error(err)
	}
}
