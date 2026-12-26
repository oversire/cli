package testmap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// goList reads the test packages of a Go module with go list.
type goList struct{ run Runner }

func newGoList(run Runner) goList { return goList{run: run} }

//nolint:gochecknoglobals // a list that no one writes
var goManifests = []string{"go.mod", "go.sum", "go.work"}

func (goList) Kind() checks.TestMapKind { return checks.TestMapGo }

func (goList) Detect(files []string) []string {
	var out []string
	for _, r := range rootsOf(files, "go.mod") {
		if !skipPath(r) {
			out = append(out, r)
		}
	}
	return out
}

func (goList) Manifests(root string) []string {
	var out []string
	for _, m := range goManifests {
		out = append(out, inRoot(root, m))
	}
	return out
}

type goPackage struct {
	ImportPath string
	Dir        string
	ForTest    string
	Standard   bool
	Module     *struct {
		Path, Dir string
		Main      bool
	}
	TestGoFiles  []string
	XTestGoFiles []string
	Imports      []string
	TestImports  []string
	XTestImports []string
	Deps         []string
	EmbedFiles   []string
	TestEmbed    []string `json:"TestEmbedFiles"`
}

func (a goList) Build(ctx context.Context, dir string) (checks.TestGraph, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, errOut, err := a.run.Run(ctx, "go", []string{"-C", dir, "list", "-e", "-deps", "-test", "-json", "./..."}, nil)
	if err != nil {
		return checks.TestGraph{}, fmt.Errorf("go list: %s", firstLine(errOut, err))
	}
	return goGraph(out, dir)
}

// goGraph makes the graph from the go list stream. dir is the module root.
func goGraph(data []byte, dir string) (checks.TestGraph, error) {
	pkgs, err := decodeGoList(data)
	if err != nil {
		return checks.TestGraph{}, err
	}
	mod := newGoMainModule(pkgs, dir)
	g := checks.TestGraph{Kind: checks.TestMapGo, Imports: mod.imports()}
	for _, t := range pkgs {
		ip, ok := strings.CutSuffix(t.ImportPath, ".test")
		if !ok || t.ForTest != "" {
			continue
		}
		p, ok := mod.plain[ip]
		if !ok || len(p.TestGoFiles)+len(p.XTestGoFiles) == 0 {
			continue
		}
		g.Units = append(g.Units, mod.unit(ip, t))
	}
	slices.SortFunc(g.Units, func(a, b checks.TestGraphUnit) int { return strings.Compare(a.Name, b.Name) })
	return g, nil
}

func decodeGoList(data []byte) ([]goPackage, error) {
	var pkgs []goPackage
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var p goPackage
		err := dec.Decode(&p)
		if errors.Is(err, io.EOF) {
			return pkgs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		pkgs = append(pkgs, p)
	}
}

// goMainModule is the packages of the module at the root, by import path.
type goMainModule struct {
	dirs  map[string]string // the folder from the root
	plain map[string]goPackage
}

func newGoMainModule(pkgs []goPackage, dir string) goMainModule {
	rel := func(abs string) string {
		r, err := filepath.Rel(dir, abs)
		if err != nil || strings.HasPrefix(r, "..") {
			return ""
		}
		return filepath.ToSlash(r)
	}
	// Dependencies come first in the stream, and a workspace has more than one main module.
	mod := ""
	for _, p := range pkgs {
		if p.Module != nil && p.Module.Main && rel(p.Module.Dir) == "." {
			mod = p.Module.Path
			break
		}
	}
	inModule := func(ip string) bool { return mod != "" && (ip == mod || strings.HasPrefix(ip, mod+"/")) }
	m := goMainModule{dirs: map[string]string{}, plain: map[string]goPackage{}}
	for _, p := range pkgs {
		if p.ForTest == "" && !p.Standard && inModule(p.ImportPath) && !strings.HasSuffix(p.ImportPath, ".test") {
			m.dirs[p.ImportPath] = rel(p.Dir)
			m.plain[p.ImportPath] = p
		}
	}
	return m
}

// imports gives the folders that each folder imports.
func (m goMainModule) imports() map[string][]string {
	out := map[string][]string{}
	for ip, p := range m.plain {
		var dirs []string
		for _, i := range slices.Concat(p.Imports, p.TestImports, p.XTestImports) {
			if d, ok := m.dirs[i]; ok && i != ip {
				dirs = append(dirs, d)
			}
		}
		slices.Sort(dirs)
		out[m.dirs[ip]] = slices.Compact(dirs)
	}
	return out
}

// unit gives the test unit of the package ip. test is its test binary in the stream.
func (m goMainModule) unit(ip string, test goPackage) checks.TestGraphUnit {
	d := m.dirs[ip]
	u := checks.TestGraphUnit{Name: d, Label: ip, Args: []string{"./" + d}}
	if d == "." {
		u.Args = []string{"."}
	}
	u.Reads = append(u.Reads, checks.TestRead{Path: d}, checks.TestRead{Path: inRoot(d, "testdata"), Deep: true})
	var deps []string
	for _, dep := range test.Deps {
		dep, _, _ = strings.Cut(dep, " ")
		if dd, ok := m.dirs[dep]; ok && dep != ip {
			deps = append(deps, dd)
		}
	}
	slices.Sort(deps)
	u.Deps = slices.Compact(deps)
	for _, dd := range u.Deps {
		u.Reads = append(u.Reads, checks.TestRead{Path: dd})
	}
	// Embedded files can be in subfolders.
	seen := map[string]bool{}
	for _, pk := range append([]string{ip}, depsByPath(test.Deps, m.dirs)...) {
		pp := m.plain[pk]
		for _, f := range slices.Concat(pp.EmbedFiles, pp.TestEmbed) {
			if fd := path.Dir(inRoot(m.dirs[pk], f)); fd != m.dirs[pk] && !seen[fd] {
				seen[fd] = true
				u.Reads = append(u.Reads, checks.TestRead{Path: fd})
			}
		}
	}
	for _, f := range goManifests {
		u.Reads = append(u.Reads, checks.TestRead{Path: f})
	}
	return u
}

func depsByPath(deps []string, dirOf map[string]string) []string {
	var out []string
	for _, d := range deps {
		d, _, _ = strings.Cut(d, " ")
		if _, ok := dirOf[d]; ok {
			out = append(out, d)
		}
	}
	return out
}

// Stale is true when the folder of a unit has no .go file, when a .go file changed in a folder that the graph does not know,
// or when a changed .go file imports an in-module package that its package did not import.
func (goList) Stale(_ context.Context, dir string, g checks.TestGraph, changed []string) (bool, error) {
	// go test fails on a removed package. changed does not show a package that was never committed.
	for _, u := range g.Units {
		if files, err := fs.Glob(os.DirFS(filepath.Join(dir, u.Name)), "*.go"); err != nil || len(files) == 0 {
			return true, err
		}
	}
	known := map[string]bool{}
	for d := range g.Imports {
		known[d] = true
	}
	mod := goModule(dir)
	for _, f := range changed {
		if slices.Contains(goManifests, f) {
			return true, nil
		}
		if !strings.HasSuffix(f, ".go") || skipPath(f) {
			continue
		}
		d := path.Dir(f)
		if !known[d] || newImport(dir, f, mod, g.Imports[d]) {
			return true, nil
		}
	}
	return false, nil
}

// newImport is true when the .go file f imports a folder of the module mod that imports does not hold.
func newImport(dir, f, mod string, imports []string) bool {
	src, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
	if err != nil {
		return false // removed: the import set can only get smaller
	}
	file, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly)
	if err != nil {
		return false // go test fails on it; the old graph is good enough
	}
	for _, im := range file.Imports {
		ip, err := strconv.Unquote(im.Path.Value)
		if err != nil || mod == "" || (ip != mod && !strings.HasPrefix(ip, mod+"/")) {
			continue
		}
		to := "."
		if ip != mod {
			to = strings.TrimPrefix(ip, mod+"/")
		}
		if to != path.Dir(f) && !slices.Contains(imports, to) {
			return true
		}
	}
	return false
}

// goModule reads the module path of go.mod in dir.
func goModule(dir string) string {
	f, err := os.Open(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if m, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "module "); ok {
			return strings.Trim(strings.TrimSpace(m), `"`)
		}
	}
	return ""
}

// goValueFlags take a value in the next word.
//
//nolint:gochecknoglobals // a set that no one writes
var goValueFlags = map[string]bool{
	"run": true, "skip": true, "count": true, "timeout": true, "tags": true, "p": true, "parallel": true, "cpu": true,
	"bench": true, "benchtime": true, "coverprofile": true, "covermode": true, "coverpkg": true, "o": true, "exec": true,
	"ldflags": true, "gcflags": true, "asmflags": true, "mod": true, "modfile": true, "shuffle": true, "fuzz": true,
	"fuzztime": true, "fuzzminimizetime": true, "cpuprofile": true, "memprofile": true, "memprofilerate": true,
	"blockprofile": true, "blockprofilerate": true, "mutexprofile": true, "mutexprofilefraction": true, "trace": true,
	"outputdir": true, "vet": true, "list": true, "C": true, "pgo": true, "overlay": true, "toolexec": true,
}

// goArgs is a go test command in parts: prefix is "go test", flags keep their order, tail starts at -args.
type goArgs struct {
	prefix, flags, pkgs, tail []string
}

func parseGoTest(argv []string) (goArgs, bool) {
	if len(argv) < 2 || path.Base(argv[0]) != "go" || argv[1] != "test" {
		return goArgs{}, false
	}
	a := goArgs{prefix: argv[:2]}
	rest := argv[2:]
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		if !strings.HasPrefix(w, "-") || w == "-" {
			a.pkgs = append(a.pkgs, w)
			continue
		}
		name := strings.TrimLeft(w, "-")
		if name == "args" {
			a.tail = rest[i:]
			break
		}
		a.flags = append(a.flags, w)
		if !strings.Contains(name, "=") && goValueFlags[name] && i+1 < len(rest) {
			i++
			a.flags = append(a.flags, rest[i])
		}
	}
	return a, true
}

// Match takes the patterns ./..., ./x/..., ./x and . . A pattern with an import path is not known.
func (goList) Match(argv []string) (Match, bool) {
	a, ok := parseGoTest(argv)
	if !ok {
		return Match{}, false
	}
	m := Match{Flags: append(slices.Clone(a.flags), a.tail...)}
	if len(a.pkgs) == 0 {
		m.Units = []string{"."}
		return m, true
	}
	for _, p := range a.pkgs {
		switch {
		case p == "./..." || p == "...":
			m.Whole = true
		case p == ".":
			m.Units = append(m.Units, ".")
		case strings.HasPrefix(p, "./"):
			p = strings.TrimSuffix(strings.TrimPrefix(p, "./"), "/")
			if strings.Contains(p, "..") && !strings.HasSuffix(p, "/...") || strings.ContainsAny(p, "*?[") {
				return Match{}, false
			}
			m.Units = append(m.Units, p)
		default:
			return Match{}, false
		}
	}
	if m.Whole {
		m.Units = nil
	}
	return m, true
}

func (goList) Rewrite(argv []string, _ Match, units []checks.TestGraphUnit) []string {
	a, _ := parseGoTest(argv)
	var pkgs []string
	for _, u := range units {
		if u.Name == "." {
			pkgs = append(pkgs, ".")
		} else {
			pkgs = append(pkgs, "./"+u.Name)
		}
	}
	slices.Sort(pkgs)
	return slices.Concat(a.prefix, a.flags, pkgs, a.tail)
}

// Results reads the ok, FAIL and ? lines, and the package lines of go test -json. The names are import paths.
func (goList) Results(output []byte) (passed, failed []string) {
	ok, bad := map[string]bool{}, map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(output))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		goResult(sc.Text(), ok, bad)
	}
	for p := range ok {
		if !bad[p] {
			passed = append(passed, p)
		}
	}
	for p := range bad {
		failed = append(failed, p)
	}
	slices.Sort(passed)
	slices.Sort(failed)
	return passed, failed
}

// goResult marks the package that one output line names.
func goResult(line string, ok, bad map[string]bool) {
	if strings.HasPrefix(line, "{") {
		var ev struct{ Action, Package, Test string }
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Test == "" && ev.Package != "" {
			switch ev.Action {
			case "pass", "skip":
				ok[ev.Package] = true
			case "fail":
				bad[ev.Package] = true
			}
		}
		return
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return
	}
	switch f[0] {
	case "ok", "?":
		ok[f[1]] = true
	case "FAIL":
		if f[1] != "" && !strings.HasPrefix(f[1], "-") {
			bad[f[1]] = true
		}
	}
}
