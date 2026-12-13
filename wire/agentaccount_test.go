package wire

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAgentAccountFixtures(t *testing.T) {
	roundTrip[AgentAccount](t, "agent-account")
	roundTrip[AgentAccountsPage](t, "agent-accounts-page")
	roundTrip[AgentAccountAck](t, "agent-account-ack")
	roundTrip[AgentAccountAckRequest](t, "agent-account-ack-request")
	roundTrip[AgentAccountAckResult](t, "agent-account-ack-result")
	roundTrip[AgentLimitLevels](t, "agent-limit-levels")
	roundTrip[AgentAccountReport](t, "agent-account-report")
}

func TestAgentLimitWindowRef(t *testing.T) {
	var a AgentAccount
	if err := Decode(fixtures(t, "agent-account")["claude-max-warn.json"], &a); err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, w := range a.Limits.Windows {
		refs = append(refs, w.Ref())
	}
	if want := []string{"five_hour", "weekly", "weekly/opus"}; !reflect.DeepEqual(refs, want) {
		t.Fatalf("refs %v, want %v", refs, want)
	}
}

func TestAgentLimitLevelRank(t *testing.T) {
	order := []AgentLimitLevel{AgentLevelUnknown, AgentLevelOK, AgentLevelWarn, AgentLevelHigh, AgentLevelReached}
	for i, l := range order {
		if l.Rank() != i {
			t.Errorf("%s: rank %d, want %d", l, l.Rank(), i)
		}
	}
	if r := AgentLimitLevel("later").Rank(); r != 0 {
		t.Errorf("unknown value: rank %d", r)
	}
}

func TestDefaultAgentLimitLevels(t *testing.T) {
	got, err := json.Marshal(DefaultAgentLimitLevels)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", "agent-limit-levels", "defaults.json"))
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, "defaults", want, got)
}
