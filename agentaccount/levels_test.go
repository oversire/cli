package agentaccount

import (
	"errors"
	"testing"

	"github.com/oversire/cli/wire"
)

func TestLevel(t *testing.T) {
	lv := wire.DefaultAgentLimitLevels
	for _, c := range []struct {
		w    wire.AgentLimitWindow
		want wire.AgentLimitLevel
	}{
		{wire.AgentLimitWindow{UsedPercent: 69.9}, wire.AgentLevelOK},
		{wire.AgentLimitWindow{UsedPercent: 70}, wire.AgentLevelWarn},
		{wire.AgentLimitWindow{UsedPercent: 90}, wire.AgentLevelHigh},
		{wire.AgentLimitWindow{UsedPercent: 100}, wire.AgentLevelReached},
		{wire.AgentLimitWindow{Below: 25}, wire.AgentLevelOK},
		{wire.AgentLimitWindow{Below: 90}, wire.AgentLevelUnknown},
	} {
		if got := Level(c.w, lv); got != c.want {
			t.Errorf("Level(%+v) = %s, want %s", c.w, got, c.want)
		}
	}
}

func TestAccountLevelRejected(t *testing.T) {
	l := &wire.AgentLimits{Rejected: true, Windows: []wire.AgentLimitWindow{
		{Key: "five_hour", UsedPercent: 40}, {Key: "weekly", UsedPercent: 64},
	}}
	windows, level := AccountLevel(l, wire.DefaultAgentLimitLevels)
	if level != wire.AgentLevelReached || windows[1].Level != wire.AgentLevelReached || windows[0].Level != wire.AgentLevelOK {
		t.Fatalf("level %s, windows %+v", level, windows)
	}
	if l.Windows[1].Level != "" {
		t.Fatal("AccountLevel changed the input")
	}
	if _, level := AccountLevel(&wire.AgentLimits{Rejected: true}, wire.DefaultAgentLimitLevels); level != wire.AgentLevelReached {
		t.Fatalf("rejected with no windows: %s", level)
	}
	if _, level := AccountLevel(nil, wire.DefaultAgentLimitLevels); level != wire.AgentLevelUnknown {
		t.Fatalf("no limits: %s", level)
	}
}

func TestCheckLevels(t *testing.T) {
	if err := CheckLevels(wire.AgentLimitLevels{WarnAt: 70, HighAt: 90}); err != nil {
		t.Fatal(err)
	}
	for _, lv := range []wire.AgentLimitLevels{{WarnAt: 90, HighAt: 70}, {WarnAt: 0, HighAt: 50}, {WarnAt: 50, HighAt: 100}} {
		if err := CheckLevels(lv); !errors.Is(err, ErrBadLevels) {
			t.Errorf("CheckLevels(%+v) = %v", lv, err)
		}
	}
}
