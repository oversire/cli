package pace

import (
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

var (
	t0  = time.Date(2026, 12, 21, 9, 5, 0, 0, time.UTC)
	glm = "opencode-9c4e7a1b3d5f2ad8"
)

// win gives a window of minutes that resets in resetIn minutes (−1: no reset time).
func win(minutes int, used float64, resetIn int) wire.AgentLimitWindow {
	w := wire.AgentLimitWindow{Key: "custom", Minutes: minutes, UsedPercent: used}
	if resetIn >= 0 {
		w.ResetsAt = ptr(t0.Add(time.Duration(resetIn) * time.Minute))
	}
	return w
}

func ptr(t time.Time) *time.Time { return &t }

func limits(rejected bool, windows ...wire.AgentLimitWindow) *wire.AgentLimits {
	return &wire.AgentLimits{Rejected: rejected, Windows: windows}
}

// acct gives an account of mbp with limits, read now.
func acct(id string, l *wire.AgentLimits) wire.AgentAccount {
	return wire.AgentAccount{ID: id, Harness: "opencode", Plan: "glm-coding-max", Machines: []string{"mbp"}, Limits: l, ReadAt: t0, Source: wire.AgentSourceProbe}
}

func TestWindowLine(t *testing.T) {
	// 107 of 300 min are gone: 80 × 107 ÷ 300.
	if got := Window(win(300, 20, 193), 20, 5, "", t0).Line; got != 28.5 {
		t.Fatalf("line %v, want 28.5", got)
	}
}

func TestWindowStates(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits *wire.AgentLimits
		state  wire.PaceLevel
		worst  string
	}{
		{"on pace", limits(false, win(300, 20, 193)), wire.PaceOnPace, "custom"},
		{"ahead over the line plus the margin", limits(false, win(300, 40, 193)), wire.PaceAhead, "custom"},
		{"at reserve at 100 minus the reserve", limits(false, win(300, 80, 193)), wire.PaceAtReserve, "custom"},
		{"no reset time", limits(false, win(300, 20, -1)), wire.PaceUnread, "custom"},
		{"no length", limits(false, win(0, 20, 193)), wire.PaceUnread, "custom"},
		{"below under the line", limits(false, below(20)), wire.PaceOnPace, "custom"},
		{"below over the line", limits(false, below(90)), wire.PaceUnread, "custom"},
		{"rejected with no window at 100: the window with the most use", limits(true, win(300, 20, 193), weekly(60)), wire.PaceAtReserve, "weekly"},
		{"rejected with no window", limits(true), wire.PaceAtReserve, ""},
	} {
		st := Account(acct(glm, c.limits), wire.DefaultPaceSettings(), "", nil, t0)
		if st.State != c.state || st.Worst != c.worst {
			t.Errorf("%s: state %s worst %q, want %s %q", c.name, st.State, st.Worst, c.state, c.worst)
		}
		if len(st.Windows) == 1 && st.Windows[0].State != c.state {
			t.Errorf("%s: window %s, want %s", c.name, st.Windows[0].State, c.state)
		}
	}
}

// below gives a window that the vendor bounds: the use is below used.
func below(used float64) wire.AgentLimitWindow {
	w := win(300, 0, 193)
	w.Below = used
	return w
}

// weekly gives a week window that resets in 7504 min: the line is 23.
func weekly(used float64) wire.AgentLimitWindow {
	w := win(10080, used, 7504)
	w.Key = "weekly"
	return w
}

func TestAheadEndsAtTheLine(t *testing.T) {
	// The line is 28.5 and the margin is 5.
	between := win(300, 32, 193)
	if got := Window(between, 20, 5, "", t0).State; got != wire.PaceOnPace {
		t.Fatalf("a window that was not ahead: %s", got)
	}
	if got := Window(between, 20, 5, wire.PaceAhead, t0).State; got != wire.PaceAhead {
		t.Fatalf("between the line and the margin: %s, want ahead", got)
	}
	if got := Window(win(300, 28.5, 193), 20, 5, wire.PaceAhead, t0).State; got != wire.PaceOnPace {
		t.Fatalf("use at the line: %s, want on_pace", got)
	}
}

func TestUntilOfAhead(t *testing.T) {
	now := time.Date(2026, 12, 21, 22, 10, 0, 0, time.UTC)
	reset := now.Add(3*time.Hour + 13*time.Minute)
	w := wire.AgentLimitWindow{Key: "five_hour", Minutes: 300, UsedPercent: 45, ResetsAt: &reset}
	pw := Window(w, 20, 5, "", now)
	// 20:23 + 45 × 300 ÷ 80 min = 23:11:45, the next minute.
	if want := time.Date(2026, 12, 21, 23, 12, 0, 0, time.UTC); pw.State != wire.PaceAhead || pw.Until == nil || !pw.Until.Equal(want) {
		t.Fatalf("%s until %v, want ahead %v", pw.State, pw.Until, want)
	}
}

func TestWorstWindowSetsTheAccount(t *testing.T) {
	l := limits(false, win(300, 16, 193), weekly(49))
	st := Account(acct(glm, l), wire.DefaultPaceSettings(), "", nil, t0)
	if st.State != wire.PaceAhead || st.Worst != "weekly" || st.Used != 49 || st.Line != 23 || st.Headroom != 41 || st.Until == nil {
		t.Fatalf("%+v", st)
	}
	if st.Windows[0].State != wire.PaceOnPace {
		t.Fatalf("the 5 h window: %+v", st.Windows[0])
	}
}

func TestReserveOfEachWindowKind(t *testing.T) {
	r := wire.PaceReserve{FiveHour: 20, Week: 10, Month: 5}
	for _, c := range []struct {
		key     string
		minutes int
		want    int
	}{
		{"five_hour", 300, 20}, {"daily", 1440, 20}, {"weekly", 10080, 10}, {"monthly", 43200, 5},
		{"custom", 720, 20}, {"custom", 1440, 20}, {"custom", 1441, 10}, {"custom", 10080, 10}, {"custom", 10081, 5},
	} {
		w := wire.AgentLimitWindow{Key: c.key, Minutes: c.minutes}
		if got := ReserveOf(w, r); got != c.want {
			t.Errorf("%s %d: reserve %d, want %d", c.key, c.minutes, got, c.want)
		}
		if got, want := int(Length(w).Minutes()), c.minutes; got != want {
			t.Errorf("%s: length %d, want %d", c.key, got, want)
		}
	}
}

func TestFailedOrStaleReadHolds(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*wire.AgentAccount)
		state  wire.PaceLevel
		holds  bool
	}{
		{"a failed read", func(a *wire.AgentAccount) { a.Error = &wire.AgentAccountError{Code: wire.AccountErrFailed} }, wire.PaceFailed, true},
		{"a read 31 min old", func(a *wire.AgentAccount) { a.ReadAt = t0.Add(-31 * time.Minute) }, wire.PaceFailed, true},
		{"a read 29 min old", func(a *wire.AgentAccount) { a.ReadAt = t0.Add(-29 * time.Minute) }, wire.PaceOnPace, false},
		{"unsupported", func(a *wire.AgentAccount) { a.Error = &wire.AgentAccountError{Code: wire.AccountErrUnsupported} }, wire.PaceUnread, false},
		{"no limits", func(a *wire.AgentAccount) { a.Limits = nil }, wire.PaceUnread, false},
	} {
		a := acct(glm, limits(false, win(300, 20, 193)))
		c.change(&a)
		st := Account(a, wire.DefaultPaceSettings(), "", nil, t0)
		if st.State != c.state || st.State.HoldsStarts() != c.holds {
			t.Errorf("%s: %s holds %v, want %s %v", c.name, st.State, st.State.HoldsStarts(), c.state, c.holds)
		}
	}
}

func TestOverrideOffAndCustomReserve(t *testing.T) {
	claude := "claude-7c1e9a40b25d3f8e3f2a"
	s := wire.DefaultPaceSettings()
	s.Accounts = []wire.PaceAccountSetting{{Account: glm, Off: true}, {Account: claude, Reserve: &wire.PaceReserve{FiveHour: 40, Week: 10, Month: 10}}}
	off := Account(acct(glm, limits(false, win(300, 20, 193))), s, "", nil, t0)
	if off.State != wire.PaceOff || off.Override != wire.PaceOverrideOff || off.Windows == nil || len(off.Windows) != 0 {
		t.Fatalf("off: %+v", off)
	}
	custom := Account(acct(claude, limits(false, win(300, 20, 193))), s, "", nil, t0)
	// 60 × 107 ÷ 300.
	if custom.State != wire.PaceOnPace || custom.Override != wire.PaceOverrideCustom || custom.Windows[0].Line != 21.4 || custom.Reserve.FiveHour != 40 {
		t.Fatalf("custom: %+v", custom)
	}
	s.On = false
	if got := Account(acct(claude, limits(false, win(300, 20, 193))), s, "", nil, t0); got.State != wire.PaceOff || got.Override != wire.PaceOverrideCustom {
		t.Fatalf("settings off: %+v", got)
	}
}

func TestHoldOfFollowsApplies(t *testing.T) {
	s := wire.DefaultPaceSettings()
	s.Applies.Delegated = false
	st := Account(acct(glm, limits(false, win(300, 45, 193))), s, "", nil, t0)
	for _, c := range []struct {
		work wire.PaceWork
		hold bool
	}{{wire.PaceWorkRun, true}, {wire.PaceWorkAutopilot, true}, {wire.PaceWorkDelegated, false}} {
		h, ok := HoldOf(st, s, c.work)
		if ok != c.hold {
			t.Fatalf("%s: hold %v, want %v", c.work, ok, c.hold)
		}
		if ok && (h.Account != glm || h.State != wire.PaceAhead || h.Window != st.Worst || h.Until != st.Until ||
			!strings.HasPrefix(h.Text, "Opencode Glm-coding-max …2ad8 is ahead of its pace: custom window at 45%, line 28.5%.")) {
			t.Fatalf("%s: %+v", c.work, h)
		}
	}
	onPace := Account(acct(glm, limits(false, win(300, 20, 193))), s, "", nil, t0)
	if _, ok := HoldOf(onPace, s, wire.PaceWorkRun); ok {
		t.Fatal("on pace holds nothing")
	}
}
