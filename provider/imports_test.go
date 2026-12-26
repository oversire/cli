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
	// obs writes the line of a vendor call, so provider and each adapter can import it.
	obsPkg = module + "internal/core/obs"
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

// adapterOf gives the adapter folder that holds dir, or "".
func adapterOf(dir string) string {
	rest, ok := strings.CutPrefix(dir, "provider/")
	name, _, _ := strings.Cut(rest, "/")
	if !ok || name == "providertest" {
		return ""
	}
	return "provider/" + name
}

func TestImports(t *testing.T) {
	rules := map[string]func(i goImport) bool{ // true: the import breaks the rule
		"provider imports only the standard library, wire, internal/vendors, internal/code, internal/checks and internal/tracker/source": func(i goImport) bool {
			first, _, _ := strings.Cut(i.path, "/")
			return i.dir == "provider" && !i.test && strings.Contains(first, ".") && i.path != module+"wire" && i.path != vendorsPkg && i.path != codePkg && i.path != checksPkg && i.path != sourcePkg
		},
		"an adapter imports only provider, wire and core/obs of this module": func(i goImport) bool {
			local, ok := strings.CutPrefix(i.path, module)
			a := adapterOf(i.dir)
			return a != "" && !i.test && ok && local != "provider" && local != "wire" && i.path != obsPkg &&
				// The adapter of the ticket store of the daemon, and its test helper.
				!(a == "provider/oversire" && (local == a || local == "internal/tracker" || strings.HasPrefix(local, "internal/core/")))
		},
		"no adapter imports os/exec": func(i goImport) bool {
			return adapterOf(i.dir) != "" && i.path == "os/exec"
		},
		"only cmd/oversire imports an adapter": func(i goImport) bool {
			local, _ := strings.CutPrefix(i.path, module)
			a := adapterOf(local)
			return a != "" && !i.test && i.dir != "cmd/oversire" && adapterOf(i.dir) != a &&
				// The one-time move tool reads the text of Plane. It goes away with the move.
				!(i.dir == "cmd/plane-move" && a == "provider/plane")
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
