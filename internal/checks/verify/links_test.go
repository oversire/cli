package verify

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLinks(t *testing.T) {
	cases := map[string]struct {
		file, body string
		want       []string // relative to the parent of the root
	}{
		"go.mod":          {"go.mod", "module x\nreplace a => ../a\nreplace (\n\tb v1.0.0 => ../b\n\tc => c2 v1\n\td => ./inner\n)\n", []string{"a", "b"}},
		"go.mod comments": {"go.mod", "module x\n// replace a => ../a\n// Local fork: replace b => ../b\nreplace c => ../c // was ../d\n", []string{"c"}},
		"go.work":         {"go.work", "go 1.22\nuse ../w1\nuse (\n\t../w2 // c\n\t.\n\t./sub\n)\n", []string{"w1", "w2"}},
		"package.json":    {"package.json", `{"dependencies":{"a":"file:../pa","b":"^1"},"devDependencies":{"c":"link:../pc"}}`, []string{"pa", "pc"}},
		"Package.swift":   {"Package.swift", `let p = Package(dependencies: [.package(path: "../sa"), .package(name: "N", path: "../sb"), .package(url: "https://x/y", from: "1.0.0")])`, []string{"sa", "sb"}},
		"none":            {"go.mod", "module x\nrequire a v1\n", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "root")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, c.file), []byte(c.body), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := Links(root)
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, w := range c.want {
				want = append(want, filepath.Join(parent, w))
			}
			if !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}
