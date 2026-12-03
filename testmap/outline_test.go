package testmap

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

func TestOutlineLimits(t *testing.T) {
	files := map[string]string{
		"go.mod": "module m\n", "web/package.json": "{}\n", "node_modules/x/package.json": "{}\n",
		".github/workflows/ci.yml": "jobs:\n  t:\n    steps:\n      - run: go test ./...\n      - run: |\n          make lint\n          npm test\n",
	}
	for i := 0; i < 12; i++ {
		files[fmt.Sprintf("deep/a/b/f%d.go", i)] = "package b\n"
	}
	dir := repo(t, files)
	o, err := Outline(context.Background(), execGit{}, dir, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Truncated || len(o.Paths) != 5 || !slices.Contains(o.Paths, "go.mod") || o.Head == "" {
		t.Fatalf("paths %v truncated %v", o.Paths, o.Truncated)
	}
	if !slices.Equal(o.Manifests, []string{"go.mod", "web/package.json"}) {
		t.Fatalf("manifests %v", o.Manifests)
	}
	if !slices.Equal(o.CICommands, []string{"go test ./...", "npm test"}) {
		t.Fatalf("ci %v", o.CICommands)
	}
	found := false
	for _, d := range o.Dirs {
		if d.Dir == "deep/a/" && d.Files == 12 {
			found = true
		}
		if d.Dir == "deep/a/b/" {
			t.Fatalf("dir past depth 2: %+v", d)
		}
	}
	if !found {
		t.Fatalf("dirs %+v", o.Dirs)
	}
}
