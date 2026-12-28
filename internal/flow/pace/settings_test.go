package pace

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	return NewStore(testDB(t), func() time.Time { return t0 })
}

// saved gives the document of the settings, or "" when there is none.
func saved(t *testing.T, s *Store) string {
	t.Helper()
	var raw json.RawMessage
	if _, err := s.docs.Get(t.Context(), settingsID, &raw); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSettingsPutChecksTheRevision(t *testing.T) {
	s := newStore(t)
	if got := s.Get(); !reflect.DeepEqual(got, DefaultPaceSettings()) {
		t.Fatalf("no document gives the defaults: %+v", got)
	}
	next := s.Get()
	next.On = false
	out, err := s.Put(next, "cli@mbp")
	if err != nil || out.Revision != 1 || out.On || out.UpdatedBy != "cli@mbp" || out.UpdatedAt == nil || !out.UpdatedAt.Equal(t0) {
		t.Fatalf("out %+v, %v", out, err)
	}
	if disk := s.Get(); !reflect.DeepEqual(disk, out) {
		t.Fatalf("saved %+v", disk)
	}
	var stale *StaleError
	if _, err := s.Put(next, "cli"); !errors.Is(err, ErrStale) || !errors.As(err, &stale) || stale.Current.Revision != 1 {
		t.Fatalf("stale: %v", err)
	}
	// via is only in the PUT body: the document keeps none.
	out.Via = "cli"
	if out, _ = s.Put(out, "cli"); out.Via != "" {
		t.Fatalf("via %q", out.Via)
	}
	if b := saved(t, s); b == "" || strings.Contains(b, "via") {
		t.Fatalf("the document holds via: %s", b)
	}
}

func TestSettingsValidate(t *testing.T) {
	s := newStore(t)
	many := make([]PaceAccountSetting, MaxPaceAccounts+1)
	for i := range many {
		many[i] = PaceAccountSetting{Account: "codex-" + strconv.Itoa(i)}
	}
	for name, change := range map[string]func(*PaceSettings){
		"reserve":   func(s *PaceSettings) { s.Reserve.Week = 91 },
		"margin":    func(s *PaceSettings) { s.Margin = 21 },
		"atReserve": func(s *PaceSettings) { s.AtReserve = "stop" },
		"wake":      func(s *PaceSettings) { s.Wake = "later" },
		"account twice": func(s *PaceSettings) {
			s.Accounts = []PaceAccountSetting{{Account: glm}, {Account: glm, Off: true}}
		},
		"too many accounts": func(s *PaceSettings) { s.Accounts = many },
		"own reserve": func(s *PaceSettings) {
			s.Accounts = []PaceAccountSetting{{Account: glm, Reserve: &PaceReserve{FiveHour: -1}}}
		},
	} {
		next := s.Get()
		change(&next)
		if _, err := s.Put(next, "cli"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err %v", name, err)
		}
	}
	if b := saved(t, s); b != "" {
		t.Fatalf("an invalid Put saved the settings: %s", b)
	}
}
