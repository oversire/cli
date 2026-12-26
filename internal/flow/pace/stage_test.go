package pace

import (
	"testing"
	"time"
)

// windowsAt gives a state with windows at the given uses, each on pace with a reserve of 20.
func windowsAt(uses ...float64) PaceState {
	st := PaceState{State: PaceOnPace, Windows: []PaceWindow{}}
	for _, u := range uses {
		st.Windows = append(st.Windows, PaceWindow{Ref: "w", Minutes: 300, Reserve: 20, Used: u, State: PaceOnPace})
	}
	return st
}

func TestStageOf(t *testing.T) {
	parkSettings := DefaultPaceSettings()
	hold := DefaultPaceSettings()
	hold.AtReserve = PaceAtReserveHold
	for _, c := range []struct {
		name     string
		st       PaceState
		settings PaceSettings
		want     Stage
	}{
		{"74", windowsAt(74), parkSettings, StageGo},
		{"75", windowsAt(75), parkSettings, StageSlow},
		{"80", windowsAt(80), parkSettings, StagePark},
		{"hold at 80", windowsAt(80), hold, StageGo},
		{"hold at 75", windowsAt(75), hold, StageGo},
		{"off", PaceState{State: PaceOff, Windows: windowsAt(90).Windows}, parkSettings, StageGo},
		{"unread", PaceState{State: PaceUnread, Windows: windowsAt(90).Windows}, parkSettings, StageGo},
		{"failed", PaceState{State: PaceFailed, Windows: windowsAt(90).Windows}, parkSettings, StageGo},
		{"the worst window wins: slow", windowsAt(20, 76), parkSettings, StageSlow},
		{"the worst window wins: park", windowsAt(76, 81), parkSettings, StagePark},
		{"a window that no one can read does not count", PaceState{State: PaceOnPace, Windows: []PaceWindow{
			{Ref: "a", Minutes: 300, Reserve: 20, Used: 20, State: PaceOnPace}, {Ref: "b", Reserve: 20, Used: 90, State: PaceUnread}}}, parkSettings, StageGo},
		{"a refusal with no window is at the reserve", PaceState{State: PaceAtReserve}, parkSettings, StagePark},
	} {
		if got := StageOf(c.st, c.settings); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestParkReasonText(t *testing.T) {
	until := time.Date(2026, 12, 22, 1, 23, 0, 0, time.UTC)
	if got := ParkReason(&until, time.UTC); got != "Parked by pace until 01:23. End your turn with PARKED." {
		t.Errorf("with a time: %q", got)
	}
	if got := ParkReason(nil, nil); got != "Parked by pace. End your turn with PARKED." {
		t.Errorf("with no time: %q", got)
	}
	want := "Slowed by pace: claude:glm is near your reserve. Start no test or build run and no subagent now. " +
		"Commit your work, then run `oversire pace gate`."
	if got := SlowReason("claude:glm"); got != want {
		t.Errorf("slow: %q", got)
	}
}
