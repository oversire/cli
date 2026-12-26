package provider_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/oversire/cli/"

const (
	// vendorsPkg holds the adapter types, the registry and the call budget.
	vendorsPkg = module + "internal/vendors"
	// checksPkg holds the seam of a CI, codePkg that of a code host.
	checksPkg = module + "internal/checks"
	codePkg   = module + "internal/code"
	// sourcePkg holds the seam of a tracker.
	sourcePkg = module + "internal/tracker/source"
)

type goImport struct {
	dir  string // the folder of the file, from the module root
	test bool
	path string
}

func TestImports(t *testing.T) {
	rules := map[string]func(i goImport) bool{ // true: the import breaks the rule
		"provider imports only the standard library, wire, internal/vendors, internal/code, internal/checks and internal/tracker/source": func(i goImport) bool {
			first, _, _ := strings.Cut(i.path, "/")
			return i.dir == "provider" && !i.test && strings.Contains(first, ".") && i.path != module+"wire" && i.path != vendorsPkg && i.path != codePkg && i.path != checksPkg && i.path != sourcePkg
		},
		"no production file imports providertest": func(i goImport) bool {
			return !i.test && i.path == module+"provider/providertest"
		},
	}
	root, files := "..", 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		files++
		for _, spec := range f.Imports {
			name, _ := strconv.Unquote(spec.Path.Value)
			i := goImport{dir: path.Dir(filepath.ToSlash(rel)), test: strings.HasSuffix(p, "_test.go"), path: name}
			for rule, broken := range rules {
				if broken(i) {
					t.Errorf("%s imports %s: %s", filepath.ToSlash(rel), name, rule)
				}
			}
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatal(files, err)
	}
}
