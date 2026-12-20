package usagelimit

import (
	"strings"
	"testing"
	"time"
)

const zaiMessage = "Usage limit reached for 5 hour. Your limit will reset at 2026-12-21 01:44:03"

var wantReset = time.Date(2026, 12, 20, 17, 44, 3, 0, time.UTC)

func TestZAIResetIsShanghaiTime(t *testing.T) {
	f := Rules.Find(Error{
		Provider: "zai-coding-plan",
		Type:     "provider.quota",
		Message:  zaiMessage,
		Body:     `{"error":{"code":"1308"}}`,
		Status:   429,
	})
	if !f.Limit || !f.ResetsAt.Equal(wantReset) || f.Code != "1308" || f.Provider != "zai-coding-plan" {
		t.Fatalf("%+v", f)
	}
}

func TestCodeAsNumber(t *testing.T) {
	f := Rules.Find(Error{
		Provider: "zai-coding-plan",
		Message:  zaiMessage,
		Body:     `{"error":{"code":1308,"message":"limit"}}`,
	})
	if !f.Limit || !f.ResetsAt.Equal(wantReset) {
		t.Fatalf("%+v", f)
	}
}

func TestOtherCodeIsUnknownReset(t *testing.T) {
	f := Rules.Find(Error{
		Provider: "zai-coding-plan",
		Type:     "provider.quota",
		Message:  zaiMessage,
		Body:     `{"error":{"code":"1310"}}`,
	})
	if !f.Limit || !f.ResetsAt.IsZero() {
		t.Fatalf("%+v", f)
	}
}

func TestOtherProviderNoRule(t *testing.T) {
	e := Error{Provider: "openai", Type: "provider.quota", Message: zaiMessage, Body: `{"error":{"code":"1308"}}`}
	if _, ok := Rules[0].Match(e); ok {
		t.Fatal("openai matched the Z.AI rule")
	}
	f := Rules.Find(e)
	if !f.Limit || !f.ResetsAt.IsZero() {
		t.Fatalf("%+v", f)
	}
	e.Type = "provider.error"
	if f := Rules.Find(e); f.Limit {
		t.Fatalf("%+v", f)
	}
}

func TestEmptyProviderMatches(t *testing.T) {
	f := Rules.Find(Error{Message: zaiMessage, Body: `{"error":{"code":1308}}`})
	if !f.Limit || !f.ResetsAt.Equal(wantReset) {
		t.Fatalf("%+v", f)
	}
}

func TestNotALimit(t *testing.T) {
	f := Rules.Find(Error{Provider: "zai", Type: "provider.error", Status: 500, Message: "internal error"})
	if f.Limit {
		t.Fatalf("%+v", f)
	}
}

func TestTimeOnlyInBody(t *testing.T) {
	f := Rules.Find(Error{
		Provider: "zai",
		Message:  "Usage limit reached.",
		Body:     `{"error":{"code":1308,"message":"Your limit will reset at 2026-12-21 01:44:03"}}`,
	})
	if !f.Limit || !f.ResetsAt.Equal(wantReset) {
		t.Fatalf("%+v", f)
	}
}

func TestBadBodyHasNoCode(t *testing.T) {
	if got := (Error{Body: "not json"}).Code(); got != "" {
		t.Fatalf("code %q", got)
	}
	e := Error{Type: "provider.quota", Message: strings.Repeat("é", 400)}
	if f := Rules.Find(e); !f.Limit || len([]rune(f.Message)) != MaxMessage {
		t.Fatalf("limit %v len %d", f.Limit, len([]rune(f.Message)))
	}
}
