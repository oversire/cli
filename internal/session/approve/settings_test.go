package approve

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/oversire/cli/internal/session"
)

var t0 = time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approvals.json")
	return NewStore(path, func() time.Time { return t0 }), path
}

func TestLoadMissingGivesDefaults(t *testing.T) {
	got, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || !reflect.DeepEqual(got, session.DefaultApprovalSettings()) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got.AutoApprove {
		t.Fatal("auto-approve must be off by default")
	}
}

func TestLoadBadFileGivesDefaultsAndError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.json")
	for _, body := range []string{"{not json", `{"revision":3,"keepGoing":{"afterSec":60,"reply":"x","limit":3}}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Load(path)
		if err == nil || !reflect.DeepEqual(got, session.DefaultApprovalSettings()) {
			t.Fatalf("%s: got %+v, %v", body, got, err)
		}
	}
}

func TestPutRaisesRevision(t *testing.T) {
	s, path := newStore(t)
	next := s.Get()
	next.AutoApprove = true
	out, err := s.Put(next, "app@mbp")
	if err != nil {
		t.Fatal(err)
	}
	if out.Revision != 1 || out.UpdatedBy != "app@mbp" || out.UpdatedAt == nil || !out.UpdatedAt.Equal(t0) || !out.AutoApprove {
		t.Fatalf("out %+v", out)
	}
	if disk, err := Load(path); err != nil || !reflect.DeepEqual(disk, out) {
		t.Fatalf("disk %+v, %v", disk, err)
	}
	out.Rules.AllBash = true
	again, err := s.Put(out, "cli@mbp")
	if err != nil || again.Revision != 2 {
		t.Fatalf("again %+v, %v", again, err)
	}
}

func TestPutStale(t *testing.T) {
	s, _ := newStore(t)
	first := s.Get()
	if _, err := s.Put(first, "cli"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Put(first, "cli")
	var stale *StaleError
	if !errors.Is(err, ErrStale) || !errors.As(err, &stale) || stale.Current.Revision != 1 {
		t.Fatalf("err %v", err)
	}
}

func TestPutInvalid(t *testing.T) {
	s, path := newStore(t)
	for name, f := range map[string]func(*session.ApprovalSettings){
		"afterSec": func(v *session.ApprovalSettings) { v.KeepGoing.AfterSec = 60 },
		"limit":    func(v *session.ApprovalSettings) { v.KeepGoing.Limit = 2 },
		"newline":  func(v *session.ApprovalSettings) { v.KeepGoing.Reply = "a\nb" },
		"empty":    func(v *session.ApprovalSettings) { v.KeepGoing.Reply = "" },
	} {
		next := s.Get()
		f(&next)
		if _, err := s.Put(next, "cli"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err %v", name, err)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an invalid Put wrote the file")
	}
}

func TestCopyOnlyWhenDifferent(t *testing.T) {
	s, path := newStore(t)
	home := session.DefaultApprovalSettings()
	home.Revision, home.UpdatedAt, home.UpdatedBy, home.AutoApprove = 5, &t0, "app@mini", true
	if changed, err := s.Copy(home); err != nil || !changed {
		t.Fatalf("first copy: %v %v", changed, err)
	}
	if disk, _ := Load(path); !reflect.DeepEqual(disk, home) {
		t.Fatalf("disk %+v", disk)
	}
	if changed, err := s.Copy(home); err != nil || changed {
		t.Fatalf("same value: %v %v", changed, err)
	}
	later := t0.Add(time.Minute)
	home.UpdatedAt = &later
	if changed, _ := s.Copy(home); !changed {
		t.Fatal("a new updatedAt must copy")
	}
	home.Revision = 2
	if changed, _ := s.Copy(home); !changed {
		t.Fatal("a lower revision must copy (home was reset)")
	}
	home.KeepGoing.Limit = 2
	if _, err := s.Copy(home); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid copy: %v", err)
	}
}
