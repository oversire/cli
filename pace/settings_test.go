package pace

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pace.json")
	return NewStore(path, func() time.Time { return t0 }), path
}

func TestSettingsPutChecksTheRevision(t *testing.T) {
	s, path := newStore(t)
	if got, err := Load(filepath.Join(t.TempDir(), "none.json")); err != nil || !reflect.DeepEqual(got, wire.DefaultPaceSettings()) {
		t.Fatalf("a missing file gives the defaults: %+v, %v", got, err)
	}
	next := s.Get()
	next.On = false
	out, err := s.Put(next, "cli@mbp")
	if err != nil || out.Revision != 1 || out.On || out.UpdatedBy != "cli@mbp" || out.UpdatedAt == nil || !out.UpdatedAt.Equal(t0) {
		t.Fatalf("out %+v, %v", out, err)
	}
	if disk, err := Load(path); err != nil || !reflect.DeepEqual(disk, out) {
		t.Fatalf("disk %+v, %v", disk, err)
	}
	var stale *StaleError
	if _, err := s.Put(next, "cli"); !errors.Is(err, ErrStale) || !errors.As(err, &stale) || stale.Current.Revision != 1 {
		t.Fatalf("stale: %v", err)
	}
	// via is only in the PUT body: the file keeps none.
	out.Via = "cli"
	if out, _ = s.Put(out, "cli"); out.Via != "" {
		t.Fatalf("via %q", out.Via)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "via") {
		t.Fatalf("the file holds via: %s", b)
	}
}

func TestSettingsValidate(t *testing.T) {
	s, path := newStore(t)
	many := make([]wire.PaceAccountSetting, wire.MaxPaceAccounts+1)
	for i := range many {
		many[i] = wire.PaceAccountSetting{Account: "codex-" + strconv.Itoa(i)}
	}
	for name, change := range map[string]func(*wire.PaceSettings){
		"reserve":   func(s *wire.PaceSettings) { s.Reserve.Week = 91 },
		"margin":    func(s *wire.PaceSettings) { s.Margin = 21 },
		"atReserve": func(s *wire.PaceSettings) { s.AtReserve = "stop" },
		"wake":      func(s *wire.PaceSettings) { s.Wake = "later" },
		"account twice": func(s *wire.PaceSettings) {
			s.Accounts = []wire.PaceAccountSetting{{Account: glm}, {Account: glm, Off: true}}
		},
		"too many accounts": func(s *wire.PaceSettings) { s.Accounts = many },
		"own reserve": func(s *wire.PaceSettings) {
			s.Accounts = []wire.PaceAccountSetting{{Account: glm, Reserve: &wire.PaceReserve{FiveHour: -1}}}
		},
	} {
		next := s.Get()
		change(&next)
		if _, err := s.Put(next, "cli"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err %v", name, err)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an invalid Put wrote the file")
	}
}
