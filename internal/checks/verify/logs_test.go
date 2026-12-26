package verify

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLogsReadFromOffset(t *testing.T) {
	l := NewLogs(t.TempDir(), MaxLog)
	w, err := l.Create("r1")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("hello "))
	got, _ := l.Read("r1", 0, 100)
	if got.Data != "hello " || got.Next != 6 || got.Done {
		t.Fatalf("got %+v", got)
	}
	_, _ = w.Write([]byte("world\n"))
	w.Close()
	if got, _ = l.Read("r1", got.Next, 100); got.Data != "world\n" || got.Next != 12 {
		t.Fatalf("got %+v", got)
	}
	if got, _ = l.Read("r1", 3, 4); got.Data != "lo w" || got.Next != 7 {
		t.Fatalf("got %+v", got)
	}
	if got, err = l.Read("none", 0, 10); err != nil || got.Data != "" {
		t.Fatalf("a missing log: %+v %v", got, err)
	}
}

func TestLogsKeepWholeCharacters(t *testing.T) {
	l := NewLogs(t.TempDir(), MaxLog)
	w, _ := l.Create("r")
	_, _ = w.Write([]byte("a✘b"))
	w.Close()
	got, _ := l.Read("r", 0, 3) // cuts inside the 3-byte character
	if got.Data != "a" || got.Next != 1 {
		t.Fatalf("got %+v", got)
	}
	if got, _ = l.Read("r", got.Next, 10); got.Data != "✘b" {
		t.Fatalf("got %+v", got)
	}
}

func TestLogsStopAtTheLimit(t *testing.T) {
	l := NewLogs(t.TempDir(), 10)
	w, _ := l.Create("r")
	if n, err := w.Write([]byte("0123456789abcdef")); err != nil || n != 16 {
		t.Fatalf("write %d %v", n, err)
	}
	if n, err := w.Write([]byte("more")); err != nil || n != 4 {
		t.Fatalf("write %d %v", n, err)
	}
	w.Close()
	got, _ := l.Read("r", 0, 1000)
	if !strings.HasPrefix(got.Data, "0123456789\n[OverSire stopped") || strings.Contains(got.Data, "abcdef") || strings.Contains(got.Data, "more") {
		t.Fatalf("got %q", got.Data)
	}
}

func TestLogsTailAndPrune(t *testing.T) {
	l := NewLogs(t.TempDir(), MaxLog)
	w, _ := l.Create("r")
	_, _ = w.Write([]byte("1\n2\n3\n4\n"))
	w.Close()
	if got, err := l.Tail("r", 2); err != nil || got != "3\n4" {
		t.Fatalf("tail %q %v", got, err)
	}
	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(l.path("r"), old, old)
	w2, _ := l.Create("keep")
	w2.Close()
	if n := l.Prune(time.Now().Add(-24 * time.Hour)); n != 1 {
		t.Fatalf("pruned %d", n)
	}
	if _, err := os.Stat(l.path("keep")); err != nil {
		t.Fatal("a new log was pruned")
	}
}
