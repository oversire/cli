//go:build !windows

package service

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// rotator gives a rotator whose one fd writes to a new log in a temp folder.
func rotator(t *testing.T, max int64) (*LogRotator, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "d.log")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Dup(int(f.Fd()))
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	r := NewLogRotator(path, slog.New(slog.DiscardHandler))
	r.Max, r.Fds = max, []int{fd}
	return r, fd
}

func write(t *testing.T, fd int, s string) {
	t.Helper()
	if _, err := unix.Write(fd, []byte(s)); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLogRotatorRotatesAboveMax(t *testing.T) {
	r, fd := rotator(t, 10)
	write(t, fd, "short\n")
	if ok, err := r.Rotate(); ok || err != nil {
		t.Fatal("rotated below Max", ok, err)
	}
	write(t, fd, "old line\n")
	if ok, err := r.Rotate(); !ok || err != nil {
		t.Fatal("no rotation at Max", ok, err)
	}
	write(t, fd, "new line\n")
	if got := read(t, r.Path+".1"); got != "short\nold line\n" {
		t.Fatalf(".1 = %q", got)
	}
	if got := read(t, r.Path); got != "new line\n" {
		t.Fatalf("log = %q", got)
	}
}

func TestLogRotatorKeepsTwo(t *testing.T) {
	r, fd := rotator(t, 4)
	for _, s := range []string{"one\n", "two\n", "three\n"} {
		write(t, fd, s)
		if ok, err := r.Rotate(); !ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if read(t, r.Path+".1") != "three\n" || read(t, r.Path+".2") != "two\n" {
		t.Fatal(read(t, r.Path+".1"), read(t, r.Path+".2"))
	}
	if _, err := os.Stat(r.Path + ".3"); err == nil {
		t.Fatal("kept a third file")
	}
}

func TestLogRotatorCutsAHugeFile(t *testing.T) {
	r, fd := rotator(t, 64)
	var b bytes.Buffer
	for i := range 40 {
		b.WriteString(strings.Repeat(string(rune('a'+i%26)), 9) + "\n")
	}
	write(t, fd, b.String())
	if ok, err := r.Rotate(); !ok || err != nil {
		t.Fatal(ok, err)
	}
	got := read(t, r.Path+".1")
	if int64(len(got)) > r.Max || !strings.HasSuffix(b.String(), got) || !strings.HasSuffix(b.String(), "\n"+got) {
		t.Fatalf("cut = %q", got)
	}
}

func TestLogRotatorLeavesAnotherFile(t *testing.T) {
	r, fd := rotator(t, 4)
	write(t, fd, "a long line\n")
	r.Path = filepath.Join(t.TempDir(), "other.log")
	if err := os.WriteFile(r.Path, []byte("a long line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.Rotate(); ok || err != nil {
		t.Fatal("rotated a file that the fd does not write", ok, err)
	}
}
