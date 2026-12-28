package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/oversire/cli/"

// The full lists of the folders of internal/, also of folders that do not exist yet. Each list is in import order.
var (
	coreOrder = []string{"core/obs", "core/store", "core/event", "core/app"}
	// coreBase holds the packages that import only core/obs and each other.
	coreBase = []string{"core/config", "core/secret", "core/proc", "core/shellcmd", "core/gitremote"}
	modules  = []string{"backup", "settings", "fleet", "vendors", "agent", "session", "ai", "tracker", "code", "checks", "usage",
		"artifact", "flow", "notify"}
	edges = []string{"adapter", "server", "cli"}
)

type goFile struct {
	path    string // from the module root, with slashes
	client  bool   // a file of an external test package (package x_test)
	imports []string
}

// unit gives the part of internal/ that holds dir, for example "core/store" or "server". "" is no part.
func unit(dir string) string {
	rest, ok := strings.CutPrefix(dir, "internal/")
	if !ok {
		return ""
	}
	name, sub, _ := strings.Cut(rest, "/")
	if name == "core" {
		sub, _, _ = strings.Cut(sub, "/")
		return path.Join(name, sub)
	}
	return name
}

func known(u string) bool {
	return slices.Contains(slices.Concat(coreOrder, coreBase, modules, edges), u)
}

// allows tells if the unit from can import the unit to.
func allows(from, to string) bool {
	core := strings.HasPrefix(to, "core/")
	switch {
	case from == to:
		return true
	case slices.Contains(coreOrder, from):
		i := slices.Index(coreOrder, to)
		return i >= 0 && i < slices.Index(coreOrder, from)
	case slices.Contains(coreBase, from):
		return to == "core/obs" || slices.Contains(coreBase, to)
	case slices.Contains(modules, from):
		i := slices.Index(modules, to)
		return core || i >= 0 && i < slices.Index(modules, from)
	default: // an edge
		return core || slices.Contains(modules, to)
	}
}

// broken gives one text for each folder with an unknown name and for each import that breaks the order.
func broken(files []goFile) []string {
	var out []string
	unknown := map[string]bool{}
	for _, f := range files {
		dir := path.Dir(f.path)
		from := unit(dir)
		if from != "" && !known(from) {
			if !unknown[from] {
				out = append(out, "internal/"+from+": the name is not in the list")
				unknown[from] = true
			}
			continue
		}
		inside := dir == "internal" || from != ""
		for _, imp := range f.imports {
			local, ours := strings.CutPrefix(imp, module)
			to := unit(local)
			switch {
			// All child processes of an adapter go through the runner of its Env.
			case from == "adapter" && imp == "os/exec" && !strings.HasSuffix(f.path, "_test.go"):
				out = append(out, f.path+" imports os/exec: an adapter does not start a process")
			case local == "internal/adapter/adaptertest" && !strings.HasSuffix(f.path, "_test.go"):
				out = append(out, f.path+" imports "+local+": only a test imports it")
			case !ours:
			case from == "ai" && local == "contract": // the prompts: the package holds only embedded data
			case inside && to == "":
				out = append(out, f.path+" imports "+local+": internal/ imports only internal/")
			// An external test is a client of its package. It can drive the package through the edges.
			// The tests of the commands run them against the real server of the daemon.
			case from == "cli" && to == "server" && strings.HasSuffix(f.path, "_test.go"):
			case from != "" && !allows(from, to) && (!f.client || !slices.Contains(edges, to)):
				out = append(out, f.path+" imports "+local+": "+from+" cannot import "+to)
			// cmd/plane-move reads the text of Plane. It goes away with the move.
			case !inside && to == "adapter" && dir != "cmd/oversire" && dir != "cmd/plane-move" && !strings.HasSuffix(f.path, "_test.go"):
				out = append(out, f.path+" imports "+local+": only cmd/oversire, cmd/plane-move and a test import an adapter")
			}
		}
	}
	return out
}

func TestImports(t *testing.T) {
	t.Parallel()
	root := ".."
	var files []goFile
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
		file := goFile{path: filepath.ToSlash(rel), client: strings.HasSuffix(p, "_test.go") && strings.HasSuffix(f.Name.Name, "_test")}
		for _, spec := range f.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			file.imports = append(file.imports, name)
		}
		files = append(files, file)
		return nil
	})
	if err != nil || len(files) == 0 {
		t.Fatal(len(files), err)
	}
	for _, text := range broken(files) {
		t.Error(text)
	}
}

func TestImportRules(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, file, imports string
		errors              int
	}{
		{"internal imports a package outside it", "internal/core/event/log.go", "cmd/oversire", 1},
		{"a core package imports a later one", "internal/core/store/store.go", "internal/core/event", 1},
		{"core imports a module", "internal/core/app/app.go", "internal/settings", 1},
		{"a base package imports store", "internal/core/proc/proc.go", "internal/core/store", 1},
		{"store imports a base package", "internal/core/store/store.go", "internal/core/proc", 1},
		{"a module imports a later one", "internal/fleet/fleet.go", "internal/vendors", 1},
		{"the ai module imports the contract", "internal/ai/prompt.go", "contract", 0},
		{"a different module imports the contract", "internal/agent/agent.go", "contract", 1},
		{"a module imports an edge", "internal/notify/notify.go", "internal/server", 1},
		{"an external test of a module imports a later one", "internal/fleet/sync_test.go", "internal/vendors", 1},
		{"an edge imports an edge", "internal/server/server.go", "internal/adapter/github", 1},
		{"a different command imports an adapter", "cmd/other/main.go", "internal/adapter/github", 1},
		{"a test outside internal imports an adapter", "cmd/other/main_test.go", "internal/adapter/github", 0},
		{"a command imports the adapter tests", "cmd/oversire/providers.go", "internal/adapter/adaptertest", 1},
		{"a folder with an unknown name", "internal/misc/misc.go", "internal/core/obs", 1},
		{"a core folder with an unknown name", "internal/core/util/util.go", "internal/core/obs", 1},
		{"a module that does not exist yet", "internal/flow/flow.go", "internal/tracker", 0},
		{"a base package imports a base package", "internal/core/gitremote/remote.go", "internal/core/proc", 0},
		{"a folder below a unit", "internal/adapter/plane/api.go", "internal/adapter/httpx", 0},
		{"cmd/oversire imports an adapter", "cmd/oversire/serve.go", "internal/adapter/github", 0},
		{"the move tool imports an adapter", "cmd/plane-move/convert.go", "internal/adapter/plane", 0},
		{"an adapter imports os/exec", "internal/adapter/plane/api.go", "os/exec", 1},
		{"an external test of a module imports an edge", "internal/fleet/sync_test.go", "internal/server", 0},
		{"a test of the commands imports the server", "internal/cli/main_test.go", "internal/server/servertest", 0},
		{"the commands import the server", "internal/cli/cli.go", "internal/server", 1},
		{"a test of the commands imports an adapter", "internal/cli/main_test.go", "internal/adapter/peer", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			imp := c.imports
			if imp != "os/exec" {
				imp = module + imp
			}
			got := broken([]goFile{{path: c.file, client: strings.HasPrefix(c.name, "an external test"), imports: []string{"context", imp}}})
			if len(got) != c.errors {
				t.Errorf("%d errors, want %d: %q", len(got), c.errors, got)
			}
		})
	}
}
