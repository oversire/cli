package agentaccount

import (
	"testing"

	"github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/agent"
)

func TestLevel(t *testing.T) {
	lv := agent.DefaultAgentLimitLevels
	for _, c := range []struct {
		w    agent.AgentLimitWindow
		want agent.AgentLimitLevel
	}{
		{agent.AgentLimitWindow{UsedPercent: 69.9}, agent.AgentLevelOK},
		{agent.AgentLimitWindow{UsedPercent: 70}, agent.AgentLevelWarn},
		{agent.AgentLimitWindow{UsedPercent: 90}, agent.AgentLevelHigh},
		{agent.AgentLimitWindow{UsedPercent: 100}, agent.AgentLevelReached},
		{agent.AgentLimitWindow{Below: 25}, agent.AgentLevelOK},
		{agent.AgentLimitWindow{Below: 90}, agent.AgentLevelUnknown},
	} {
		if got := Level(c.w, lv); got != c.want {
			t.Errorf("Level(%+v) = %s, want %s", c.w, got, c.want)
		}
	}
}

func TestAccountLevelRejected(t *testing.T) {
	l := &agent.AgentLimits{Rejected: true, Windows: []agent.AgentLimitWindow{
		{Key: "five_hour", UsedPercent: 40}, {Key: "weekly", UsedPercent: 64},
	}}
	windows, level := AccountLevel(l, agent.DefaultAgentLimitLevels)
	if level != agent.AgentLevelReached || windows[1].Level != agent.AgentLevelReached || windows[0].Level != agent.AgentLevelOK {
		t.Fatalf("level %s, windows %+v", level, windows)
	}
	if l.Windows[1].Level != "" {
		t.Fatal("AccountLevel changed the input")
	}
	if _, level := AccountLevel(&agent.AgentLimits{Rejected: true}, agent.DefaultAgentLimitLevels); level != agent.AgentLevelReached {
		t.Fatalf("rejected with no windows: %s", level)
	}
	if _, level := AccountLevel(nil, agent.DefaultAgentLimitLevels); level != agent.AgentLevelUnknown {
		t.Fatalf("no limits: %s", level)
	}
}

func TestCheckLevels(t *testing.T) {
	if err := CheckLevels(agent.AgentLimitLevels{WarnAt: 70, HighAt: 90}); err != nil {
		t.Fatal(err)
	}
	for _, lv := range []agent.AgentLimitLevels{{WarnAt: 90, HighAt: 70}, {WarnAt: 0, HighAt: 50}, {WarnAt: 50, HighAt: 100}} {
		if err := CheckLevels(lv); !app.Invalid.Of(err) {
			t.Errorf("CheckLevels(%+v) = %v", lv, err)
		}
	}
}
