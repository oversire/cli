package testmap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// cargo reads the members of a Cargo workspace with cargo metadata.
// A unit is a member. Name is the package name, Label the crate name of its lib (or first bin), as the test output names it.
type cargo struct{ run Runner }

func newCargo(run Runner) cargo { return cargo{run: run} }

//nolint:gochecknoglobals // a list that no one writes
var cargoShared = []string{"Cargo.toml", "Cargo.lock", ".cargo/config.toml", "rust-toolchain.toml", "rust-toolchain"}

func (cargo) Kind() checks.TestMapKind { return checks.TestMapCargo }

// Detect gives the top Cargo.toml folders. A Cargo.toml under another one is a member of its workspace.
func (cargo) Detect(files []string) []string {
	var out []string
	for _, r := range rootsOf(files, "Cargo.toml") {
		if skipPath(r) {
			continue
		}
		if !slices.ContainsFunc(out, func(top string) bool { return top == "." || strings.HasPrefix(r, top+"/") }) {
			out = append(out, r)
		}
	}
	return out
}

func (cargo) Manifests(root string) []string {
	out := []string{inRoot(root, "**/Cargo.toml")}
	for _, f := range cargoShared[1:] {
		out = append(out, inRoot(root, f))
	}
	return out
}

type cargoMetadata struct {
	Packages []struct {
		Name         string `json:"name"`
		ID           string `json:"id"`
		ManifestPath string `json:"manifest_path"`
		Dependencies []struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"dependencies"`
		Targets []struct {
			Name string   `json:"name"`
			Kind []string `json:"kind"`
		} `json:"targets"`
	} `json:"packages"`
	Members []string `json:"workspace_members"`
}

func (a cargo) Build(ctx context.Context, dir string) (checks.TestGraph, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, errOut, err := a.run.Run(ctx, "cargo", []string{"metadata", "--format-version", "1", "--no-deps", "--offline", "--manifest-path", filepath.Join(dir, "Cargo.toml")}, nil)
	if err != nil {
		return checks.TestGraph{}, fmt.Errorf("cargo metadata: %s", firstLine(errOut, err))
	}
	return cargoGraph(out, dir)
}

// cargoGraph makes the graph from the metadata JSON. dir is the suite root. Each member reads its folder,
// the folders of its path deps (transitive) and the shared Cargo files.
func cargoGraph(data []byte, dir string) (checks.TestGraph, error) {
	var md cargoMetadata
	if err := json.Unmarshal(data, &md); err != nil {
		return checks.TestGraph{}, fmt.Errorf("cargo metadata: %w", err)
	}
	members, byDir := cargoMembers(md, dir)
	g := checks.TestGraph{Kind: checks.TestMapCargo}
	for name, m := range members {
		seen := map[string]bool{m.dir: true}
		queue := slices.Clone(m.deps)
		reads := []checks.TestRead{{Path: m.dir, Deep: true}}
		var deps []string
		for len(queue) > 0 {
			d := queue[0]
			queue = queue[1:]
			if seen[d] {
				continue
			}
			seen[d] = true
			reads = append(reads, checks.TestRead{Path: d, Deep: true})
			if n, ok := byDir[d]; ok {
				deps = append(deps, n)
				queue = append(queue, members[n].deps...)
			}
		}
		for _, f := range cargoShared {
			reads = append(reads, checks.TestRead{Path: f})
		}
		slices.Sort(deps)
		g.Units = append(g.Units, checks.TestGraphUnit{Name: name, Label: m.crate, Deps: deps, Reads: compactReads(reads)})
	}
	slices.SortFunc(g.Units, func(a, b checks.TestGraphUnit) int { return strings.Compare(a.Name, b.Name) })
	return g, nil
}

type cargoMember struct {
	dir, crate string
	deps       []string // folders of the path deps
}

// cargoMembers gives the workspace members in the suite root, by package name, and the package name of each folder.
func cargoMembers(md cargoMetadata, dir string) (members map[string]cargoMember, byDir map[string]string) {
	rel := func(abs string) (string, bool) {
		r, err := filepath.Rel(dir, abs)
		r = filepath.ToSlash(r)
		return r, err == nil && r != ".." && !strings.HasPrefix(r, "../")
	}
	members, byDir = map[string]cargoMember{}, map[string]string{}
	libs := []string{"lib", "rlib", "dylib", "cdylib", "staticlib", "proc-macro"}
	for _, p := range md.Packages {
		if !slices.Contains(md.Members, p.ID) {
			continue
		}
		d, ok := rel(filepath.Dir(p.ManifestPath))
		if !ok {
			continue
		}
		m := cargoMember{dir: d}
		for _, kinds := range [][]string{libs, {"bin"}} {
			for _, t := range p.Targets {
				if m.crate == "" && slices.ContainsFunc(t.Kind, func(k string) bool { return slices.Contains(kinds, k) }) {
					m.crate = t.Name
				}
			}
		}
		for _, dep := range p.Dependencies {
			if dd, ok := rel(dep.Path); ok && dep.Path != "" {
				m.deps = append(m.deps, dd)
			}
		}
		members[p.Name], byDir[d] = m, p.Name
	}
	return members, byDir
}

// Stale is false: a new member or path dep changes a Cargo.toml, and that is a manifest.
func (cargo) Stale(context.Context, string, checks.TestGraph, []string) (bool, error) {
	return false, nil
}

// cargoValueFlags take a value in the next word.
//
//nolint:gochecknoglobals // a set that no one writes
var cargoValueFlags = map[string]bool{
	"-F": true, "--features": true, "--target": true, "--profile": true, "-j": true, "--jobs": true, "--test": true,
	"--bench": true, "--bin": true, "--example": true, "--target-dir": true, "--message-format": true, "--color": true,
	"--config": true, "-Z": true, "--lockfile-path": true,
}

type cargoArgs struct {
	lead, units, flags []string
	whole              bool
}

func parseCargoTest(argv []string) (cargoArgs, bool) {
	if len(argv) < 2 || path.Base(argv[0]) != "cargo" {
		return cargoArgs{}, false
	}
	i := 1
	if strings.HasPrefix(argv[1], "+") { // a toolchain, as in cargo +nightly test
		i = 2
	}
	if i >= len(argv) || (argv[i] != "test" && argv[i] != "t") {
		return cargoArgs{}, false
	}
	c := cargoArgs{lead: argv[:i+1]}
	if !c.read(argv[i+1:]) {
		return cargoArgs{}, false
	}
	for _, u := range c.units {
		if strings.ContainsAny(u, "*?[@:") {
			return cargoArgs{}, false // a pattern or a package spec with a version
		}
	}
	if len(c.units) == 0 {
		c.whole = true
	}
	return c, true
}

// read takes the words after "test". It gives false for a word that stops a selection.
func (c *cargoArgs) read(rest []string) bool {
	for j := 0; j < len(rest); j++ {
		w := rest[j]
		if w == "--" {
			c.flags = append(c.flags, rest[j:]...)
			break
		}
		if v, next, ok := flagValue(rest, j, "-p"); ok {
			c.units, j = append(c.units, v), next
			continue
		}
		if v, next, ok := flagValue(rest, j, "--package"); ok {
			c.units, j = append(c.units, v), next
			continue
		}
		name, _, _ := strings.Cut(w, "=")
		switch {
		case w == "--workspace" || w == "--all":
			c.whole = true
		case name == "--exclude" || name == "--manifest-path":
			return false
		case cargoValueFlags[w] && j+1 < len(rest):
			c.flags = append(c.flags, w, rest[j+1])
			j++
		default:
			c.flags = append(c.flags, w) // a flag or a test name filter
		}
	}
	return true
}

// Match takes cargo test. --workspace, or no -p, is Whole. A test name filter goes into Flags.
// Note: in a workspace with a root package, cargo test with no -p runs only that package; the match still is Whole.
func (cargo) Match(argv []string) (Match, bool) {
	c, ok := parseCargoTest(argv)
	if !ok {
		return Match{}, false
	}
	if c.whole {
		c.units = nil
	}
	return Match{Whole: c.whole, Units: c.units, Flags: c.flags}, true
}

func (cargo) Rewrite(argv []string, _ Match, units []checks.TestGraphUnit) []string {
	c, ok := parseCargoTest(argv)
	if !ok || len(units) == 0 {
		return argv
	}
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = u.Name
	}
	slices.Sort(names)
	out := slices.Clone(c.lead)
	for _, n := range names {
		out = append(out, "-p", n)
	}
	return append(out, c.flags...)
}

var (
	cargoRunning = regexp.MustCompile(`^\s*Running .*\(.*deps[/\\]([A-Za-z0-9_]+)-[0-9a-f]+(?:\.exe)?\)`)
	cargoDoc     = regexp.MustCompile(`^\s*Doc-tests ([A-Za-z0-9_]+)`)
	cargoResult  = regexp.MustCompile(`^test result: (ok|FAILED)\.`)
	cargoNoBuild = regexp.MustCompile("^error: could not compile `([^`]+)`")
	cargoRerun   = regexp.MustCompile("^error: test failed, to rerun pass `-p ([^ `]+)")
	cargoError   = regexp.MustCompile(`^error(\[|:)`)
)

// Results reads the Running and Doc-tests lines and the test result lines. They give crate names.
// The "to rerun pass -p" and "could not compile" lines give package names.
// An integration test binary has its own crate name, so a failed run gives no pass at all.
func (cargo) Results(output []byte) (passed, failed []string) {
	seen, bad := map[string]bool{}, map[string]bool{}
	runFailed, current := false, ""
	sc := bufio.NewScanner(bytes.NewReader(output))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case cargoRunning.MatchString(line):
			current = cargoRunning.FindStringSubmatch(line)[1]
			seen[current] = true
		case cargoDoc.MatchString(line):
			current = cargoDoc.FindStringSubmatch(line)[1]
			seen[current] = true
		case cargoResult.MatchString(line):
			if cargoResult.FindStringSubmatch(line)[1] == "FAILED" {
				runFailed = true
				if current != "" {
					bad[current] = true
				}
			}
		case cargoRerun.MatchString(line):
			runFailed = true
			bad[cargoRerun.FindStringSubmatch(line)[1]] = true
		case cargoNoBuild.MatchString(line):
			runFailed = true
			bad[cargoNoBuild.FindStringSubmatch(line)[1]] = true
		case cargoError.MatchString(line):
			runFailed = true
		}
	}
	for n := range bad {
		failed = append(failed, n)
	}
	if !runFailed {
		for n := range seen {
			passed = append(passed, n)
		}
	}
	slices.Sort(passed)
	slices.Sort(failed)
	return passed, failed
}
