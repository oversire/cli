package approve

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSwitchOffAndOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals-sessions.json")
	s := NewSwitches(path)
	if s.Off("a") {
		t.Fatal("a new session is on")
	}
	if err := s.Set("a", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("b", false); err != nil {
		t.Fatal(err)
	}
	off, err := LoadSwitches(path)
	if err != nil || !off["a"] || !off["b"] || len(off) != 2 {
		t.Fatalf("off %v, %v", off, err)
	}
	if !s.Off("a") {
		t.Fatal("a is off")
	}
	if err := s.Set("a", true); err != nil {
		t.Fatal(err)
	}
	if s.Off("a") || !s.Off("b") {
		t.Fatal("only a is on again")
	}
}

func TestForget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals-sessions.json")
	s := NewSwitches(path)
	if err := s.Set("a", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Forget("a"); err != nil {
		t.Fatal(err)
	}
	if off, _ := LoadSwitches(path); len(off) != 0 {
		t.Fatalf("off %v", off)
	}
	if err := s.Forget("never"); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSwitchesMissingFile(t *testing.T) {
	off, err := LoadSwitches(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || off == nil || len(off) != 0 {
		t.Fatalf("off %v, %v", off, err)
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if off, err := LoadSwitches(bad); err == nil || len(off) != 0 {
		t.Fatalf("bad file: %v, %v", off, err)
	}
}
