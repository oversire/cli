package digest

import (
	"path/filepath"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"
)

func TestForHarnessCodex(t *testing.T) {
	home := t.TempDir()
	r, err := ForHarness(Codex, home)
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := r.(*TranscriptReader)
	if !ok {
		t.Fatalf("reader type %T", r)
	}
	if tr.harness != agentwire.Codex || tr.home != filepath.Join(home, ".codex") {
		t.Fatalf("reader = %+v", tr)
	}
	if _, err := ForHarness("omp", home); err == nil || !strings.Contains(err.Error(), "Only claude and codex are supported.") {
		t.Fatalf("omp error = %v", err)
	}
}
