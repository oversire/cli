package agentaccount

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
)

var human = Actor{Type: event.ActorHuman, Name: "Sam Lee", Via: "app@mbp", Machine: "mbp"}

// twoWindows merges an account with five_hour at 82% (Warn) and weekly at 40% (ok).
func twoWindows(t *testing.T) (*testLedger, *time.Time) {
	tl := newTestLedger(t)
	reset := ptr(t0.Add(2 * time.Hour))
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(82, reset), agent.AgentLimitWindow{Key: "weekly", Minutes: 10080, UsedPercent: 40}))
	tl.rows()
	return tl, reset
}

func TestAckOneWindow(t *testing.T) {
	tl, reset := twoWindows(t)
	tl.now = t0.Add(time.Minute)
	res, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID, Window: "five_hour", Via: "app@mbp"}, human)
	if err != nil {
		t.Fatal(err)
	}
	want := agent.AgentAccountAck{Account: acctID, Window: "five_hour", Level: agent.AgentLevelWarn, ResetsAt: reset, By: "Sam Lee", At: tl.now}
	if len(res.Acks) != 1 || res.Acks[0].Account != want.Account || res.Acks[0].Level != want.Level || !res.Acks[0].At.Equal(want.At) ||
		res.Acks[0].By != want.By || !res.Acks[0].ResetsAt.Equal(*reset) {
		t.Fatalf("acks %+v", res.Acks)
	}
	if page := tl.Page(); len(page.Acks) != 1 {
		t.Fatalf("page acks %+v", page.Acks)
	}
	rows := tl.rows()
	if len(rows) != 1 {
		t.Fatalf("rows %v", kinds(rows))
	}
	d := rows[0]
	if want := "limits:" + acctID + ":five_hour:" + itoa(reset.Unix()) + ":warn:ack:" + itoa(tl.now.UnixMilli()); d.ID != want {
		t.Fatalf("id %s, want %s", d.ID, want)
	}
	if d.ActorType != event.ActorHuman || d.Actor != "" || d.Via != "app@mbp" {
		t.Fatalf("row %+v", d)
	}
	if d.Summary != "Warn acknowledged: Claude …3f2a, 5 h window" {
		t.Fatalf("summary %q", d.Summary)
	}
}

func TestAckAll(t *testing.T) {
	tl, _ := twoWindows(t)
	res, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{}, human)
	if err != nil || len(res.Acks) != 1 || res.Acks[0].Window != "five_hour" {
		t.Fatalf("acks %+v %v", res.Acks, err)
	}
}

func TestAckSkipsAHigherLevel(t *testing.T) {
	tl := newTestLedger(t)
	tl.merge("mbp", loginRow("mbp", t0, fiveHour(93, nil)))
	res, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID, Window: "five_hour", Level: agent.AgentLevelWarn}, human)
	if err != nil || len(res.Acks) != 0 {
		t.Fatalf("acks %+v %v", res.Acks, err)
	}
}

func TestAckTwiceAddsNothing(t *testing.T) {
	tl, _ := twoWindows(t)
	if _, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID}, human); err != nil {
		t.Fatal(err)
	}
	tl.now = t0.Add(time.Minute)
	res, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID}, human)
	if err != nil || len(res.Acks) != 0 || len(tl.Page().Acks) != 1 {
		t.Fatalf("acks %+v %v", res.Acks, err)
	}
	if rows := tl.rows(); len(rows) != 1 {
		t.Fatalf("rows %v", kinds(rows))
	}
}

func TestAckUndo(t *testing.T) {
	tl, _ := twoWindows(t)
	if _, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID}, human); err != nil {
		t.Fatal(err)
	}
	tl.rows()
	tl.now = t0.Add(time.Minute)
	res, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID, Undo: true}, human)
	if err != nil || len(res.Acks) != 1 || len(tl.Page().Acks) != 0 {
		t.Fatalf("acks %+v %v", res.Acks, err)
	}
	rows := tl.rows()
	if len(rows) != 1 || !strings.Contains(rows[0].ID, ":unack:"+itoa(tl.now.UnixMilli())) {
		t.Fatalf("rows %+v", rows)
	}
	var p ackPayload
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.Action != "undone" {
		t.Fatalf("payload %s", rows[0].Payload)
	}
	if !strings.Contains(rows[0].Summary, "removed") {
		t.Fatalf("summary %q", rows[0].Summary)
	}
}

func TestAckByAnAgent(t *testing.T) {
	tl, _ := twoWindows(t)
	by := Actor{Type: event.ActorAgent, Name: "claude/5b1e2c4d", Via: "cli", Machine: "mbp"}
	res, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{}, by)
	if err != nil || len(res.Acks) != 1 || res.Acks[0].By != "claude/5b1e2c4d" {
		t.Fatalf("acks %+v %v", res.Acks, err)
	}
	if rows := tl.rows(); rows[0].ActorType != event.ActorAgent || rows[0].Actor != "claude/5b1e2c4d" {
		t.Fatalf("row %+v", rows[0])
	}
}

func TestAckUnknownAccount(t *testing.T) {
	tl, _ := twoWindows(t)
	_, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: "codex-0000"}, human)
	if !app.NotFound.Of(err) || err.Error() != "No agent account codex-0000." {
		t.Fatalf("err %v", err)
	}
	_, err = tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID, Window: "monthly"}, human)
	if !app.NotFound.Of(err) || err.Error() != acctID+" has no window monthly." {
		t.Fatalf("err %v", err)
	}
}

func TestSetLevelsWritesSettingsChanged(t *testing.T) {
	tl := newTestLedger(t)
	got, err := tl.SetLevels(context.Background(), agent.AgentLimitLevels{WarnAt: 60, HighAt: 90, Via: "cli"}, human)
	if err != nil || got != (agent.AgentLimitLevels{WarnAt: 60, HighAt: 90}) {
		t.Fatalf("levels %+v %v", got, err)
	}
	rows := tl.rows()
	if len(rows) != 1 || rows[0].Kind != settings.KindSettingsChanged || rows[0].Via != "app@mbp" || rows[0].ActorType != event.ActorHuman {
		t.Fatalf("rows %+v", rows)
	}
	var p struct {
		Section string   `json:"section"`
		Keys    []string `json:"keys"`
		From    string   `json:"from"`
	}
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.Section != "limits" || !slices.Equal(p.Keys, []string{"warnAt"}) || p.From != "mbp" {
		t.Fatalf("payload %s", rows[0].Payload)
	}
	if _, err := tl.SetLevels(context.Background(), agent.AgentLimitLevels{WarnAt: 60, HighAt: 90}, human); err != nil {
		t.Fatal(err)
	}
	if rows := tl.rows(); len(rows) != 0 {
		t.Fatalf("the same values: rows %v", kinds(rows))
	}
	if _, err := tl.SetLevels(context.Background(), agent.AgentLimitLevels{WarnAt: 90, HighAt: 70}, human); !app.Invalid.Of(err) {
		t.Fatalf("err %v", err)
	}
	if tl.Page().Levels != (agent.AgentLimitLevels{WarnAt: 60, HighAt: 90}) {
		t.Fatalf("levels %+v", tl.Page().Levels)
	}
}

func TestSetLevelsRaisesAndDropsAcks(t *testing.T) {
	tl, _ := twoWindows(t)
	if _, err := tl.Ack(context.Background(), agent.AgentAccountAckRequest{Account: acctID}, human); err != nil {
		t.Fatal(err)
	}
	tl.rows()
	if _, err := tl.SetLevels(context.Background(), agent.AgentLimitLevels{WarnAt: 60, HighAt: 80}, human); err != nil {
		t.Fatal(err)
	}
	rows := tl.rows()
	if got := kinds(rows); !slices.Equal(got, []string{settings.KindSettingsChanged, agent.KindLimitsWarned}) {
		t.Fatalf("rows %v", got)
	}
	if !strings.HasSuffix(rows[1].ID, ":high") {
		t.Fatalf("id %s", rows[1].ID)
	}
	page := tl.Page()
	if len(page.Acks) != 0 || page.Accounts[0].Level != agent.AgentLevelHigh {
		t.Fatalf("page %+v", page)
	}
}
