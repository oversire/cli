package wire

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApprovalFixturesDecode(t *testing.T) {
	roundTrip[ApprovalSettings](t, "approval-settings")
	roundTrip[ApprovalActivity](t, "approval-activity")
	roundTrip[KeepGoingSwitch](t, "keep-going-switch")
	for _, name := range []string{"turn-keep-going.json", "turn-keep-going-stopped.json"} {
		data := fixtures(t, "daemon-question")[name]
		var q DaemonQuestion
		if err := Decode(data, &q); err != nil || q.KeepGoing == nil {
			t.Fatalf("%s: %v %+v", name, err, q.KeepGoing)
		}
		out, _ := json.Marshal(q)
		sameJSON(t, name, data, out)
	}
	data := fixtures(t, "daemon-session")["keep-going.json"]
	var s DaemonSession
	if err := Decode(data, &s); err != nil || s.Auto == nil || !s.Auto.KeepGoing || s.Auto.Allowed != 41 {
		t.Fatalf("session: %v %+v", err, s.Auto)
	}
	out, _ := json.Marshal(s)
	sameJSON(t, "keep-going.json", data, out)
}

func TestApprovalEventFixtures(t *testing.T) {
	cat, err := LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{KindApprovalAllowed, KindApprovalHeld, KindKeepGoingAnswered, KindKeepGoingSkipped} {
		if _, ok := cat[kind]; !ok {
			t.Errorf("%s is not in the catalog", kind)
		}
	}
}

func TestDefaultsMatchFixture(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "contract", "fixtures", "approval-settings", "defaults.json"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(DefaultApprovalSettings())
	sameJSON(t, "defaults", want, got)
	if err := DefaultApprovalSettings().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]func(*ApprovalSettings){
		"afterSec": func(s *ApprovalSettings) { s.KeepGoing.AfterSec = 60 },
		"limit":    func(s *ApprovalSettings) { s.KeepGoing.Limit = 2 },
		"empty":    func(s *ApprovalSettings) { s.KeepGoing.Reply = "" },
		"long":     func(s *ApprovalSettings) { s.KeepGoing.Reply = strings.Repeat("é", 501) },
		"newline":  func(s *ApprovalSettings) { s.KeepGoing.Reply = "a\nb" },
		"return":   func(s *ApprovalSettings) { s.KeepGoing.Reply = "a\rb" },
	}
	for name, f := range cases {
		s := DefaultApprovalSettings()
		f(&s)
		if s.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	ok := DefaultApprovalSettings()
	ok.KeepGoing.AfterSec, ok.KeepGoing.Limit, ok.KeepGoing.Reply = 0, 0, strings.Repeat("é", 500)
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateAfterLimit(t *testing.T) {
	base := func() ApprovalSettings {
		s := DefaultApprovalSettings()
		s.AfterLimit = &AfterLimitSettings{On: true, WaitSec: 60, Text: "continue", Cap: 3}
		return s
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*ApprovalSettings){
		"wait": func(s *ApprovalSettings) { s.AfterLimit.WaitSec = 45 },
		"cap":  func(s *ApprovalSettings) { s.AfterLimit.Cap = 2 },
		"text": func(s *ApprovalSettings) { s.AfterLimit.Text = "a\nb" },
		"long": func(s *ApprovalSettings) { s.AfterLimit.Text = strings.Repeat("é", 501) },
		"none": func(s *ApprovalSettings) { s.AfterLimit.Text = "" },
	}
	for name, f := range bad {
		s := base()
		f(&s)
		if s.Validate() == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if got := DefaultApprovalSettings().LimitResume(); !got.On || got.WaitSec != 60 || got.Text != "continue" || got.Cap != 3 {
		t.Fatalf("defaults %+v", got)
	}
}

func TestRuleAndGroupSwitches(t *testing.T) {
	s := DefaultApprovalSettings()
	if !s.Rules.On(RuleWorktreeBash) || s.Rules.On(RuleAllBash) || s.Rules.On("other") {
		t.Fatal("rules")
	}
	if !s.AlwaysAsk.On(GroupPush) || !s.AlwaysAsk.On("other") {
		t.Fatal("groups: an unknown group asks")
	}
	s.AlwaysAsk.System = false
	if s.AlwaysAsk.On(GroupSystem) {
		t.Fatal("system is off")
	}
	for _, r := range ApprovalRuleList {
		if r.Title() == string(r) {
			t.Errorf("no title for %s", r)
		}
	}
	for _, g := range AskGroupList {
		if g.Title() == string(g) {
			t.Errorf("no title for %s", g)
		}
	}
}
