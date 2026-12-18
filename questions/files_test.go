package questions

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestQuestionsFilesFind(t *testing.T) {
	root := t.TempDir()
	projects := filepath.Join(root, "projects")
	p := filepath.Join(projects, "-work-app", "abc.jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	files := NewFiles(projects, nil)
	got, err := files.Find(context.Background(), "/work/app", "abc", "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, g := range got {
		if g == p {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("Find = %v, want %s", got, p)
	}
	// A projects folder directly under a temp dir still finds the session by its path.
	direct := t.TempDir()
	q := filepath.Join(direct, "-work-app", "def.jsonl")
	if err := os.MkdirAll(filepath.Dir(q), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(q, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = NewFiles(direct, nil).Find(context.Background(), "/work/app", "def", "")
	if err != nil || len(got) == 0 || got[0] != q {
		t.Fatalf("Find in a plain projects folder = %v, %v; want %s", got, err, q)
	}
}
