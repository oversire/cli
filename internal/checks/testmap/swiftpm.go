package testmap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// swiftPM reads the test targets of a Swift package with swift package describe.
type swiftPM struct{ run Runner }

func newSwiftPM(run Runner) swiftPM { return swiftPM{run: run} }

func (swiftPM) Kind() checks.TestMapKind { return checks.TestMapSwiftPM }

func (swiftPM) Detect(files []string) []string {
	var out []string
	for _, r := range rootsOf(files, "Package.swift") {
		if !skipPath(r) {
			out = append(out, r)
		}
	}
	return out
}

func (swiftPM) Manifests(root string) []string {
	return []string{inRoot(root, "Package.swift"), inRoot(root, "Package.resolved")}
}

type swiftDescribe struct {
	Targets []struct {
		Name string   `json:"name"`
		Type string   `json:"type"`
		Path string   `json:"path"`
		Deps []string `json:"target_dependencies"`
	} `json:"targets"`
}

func (a swiftPM) Build(ctx context.Context, dir string) (checks.TestGraph, error) {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	// describe only reads the manifest: --ignore-lock keeps it from waiting for a build in the same folder.
	out, errOut, err := a.run.Run(ctx, "swift", []string{"package", "--ignore-lock", "--package-path", dir, "describe", "--type", "json"}, nil)
	if err != nil {
		return checks.TestGraph{}, fmt.Errorf("swift package describe: %s", firstLine(errOut, err))
	}
	return swiftGraph(out)
}

// swiftGraph makes the graph from the describe JSON. Each test target reads its folder, the folders of its target deps
// (transitive), Package.swift and Package.resolved.
func swiftGraph(data []byte) (checks.TestGraph, error) {
	var d swiftDescribe
	if err := json.Unmarshal(data, &d); err != nil {
		return checks.TestGraph{}, fmt.Errorf("swift package describe: %w", err)
	}
	paths, deps := map[string]string{}, map[string][]string{}
	for _, t := range d.Targets {
		paths[t.Name], deps[t.Name] = t.Path, t.Deps
	}
	g := checks.TestGraph{Kind: checks.TestMapSwiftPM}
	for _, t := range d.Targets {
		if t.Type != "test" {
			continue
		}
		seen := map[string]bool{t.Name: true}
		queue := slices.Clone(t.Deps)
		var all []string
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			if seen[n] {
				continue
			}
			seen[n] = true
			all = append(all, n)
			queue = append(queue, deps[n]...)
		}
		slices.Sort(all)
		u := checks.TestGraphUnit{Name: t.Name, Deps: all, Reads: []checks.TestRead{{Path: path.Clean(t.Path), Deep: true}}}
		for _, n := range all {
			if p := paths[n]; p != "" {
				u.Reads = append(u.Reads, checks.TestRead{Path: path.Clean(p), Deep: true})
			}
		}
		u.Reads = append(u.Reads, checks.TestRead{Path: "Package.swift"}, checks.TestRead{Path: "Package.resolved"})
		g.Units = append(g.Units, u)
	}
	slices.SortFunc(g.Units, func(a, b checks.TestGraphUnit) int { return strings.Compare(a.Name, b.Name) })
	return g, nil
}

// Stale is false: a new target or folder changes Package.swift, and that changes the manifest hash.
func (swiftPM) Stale(context.Context, string, checks.TestGraph, []string) (bool, error) {
	return false, nil
}

// Match takes swift test with no filter. Other flags go into the key.
func (swiftPM) Match(argv []string) (Match, bool) {
	if len(argv) < 2 || path.Base(argv[0]) != "swift" || argv[1] != "test" {
		return Match{}, false
	}
	m := Match{Whole: true}
	for _, a := range argv[2:] {
		name, _, _ := strings.Cut(a, "=")
		if name == "--filter" || name == "--skip" || name == "-s" || name == "--specifier" {
			return Match{}, false
		}
		m.Flags = append(m.Flags, a)
	}
	return m, true
}

func (swiftPM) Rewrite(argv []string, _ Match, units []checks.TestGraphUnit) []string {
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = regexp.QuoteMeta(u.Name)
	}
	slices.Sort(names)
	return append(slices.Clone(argv), "--filter", `^(`+strings.Join(names, "|")+`)\.`)
}

var (
	xcCase  = regexp.MustCompile(`Test Case '-\[([A-Za-z0-9_]+)\.[A-Za-z0-9_.]+ [A-Za-z0-9_:]+\]' (passed|failed)`)
	xcIssue = regexp.MustCompile(`error: -\[([A-Za-z0-9_]+)\.[A-Za-z0-9_.]+ [A-Za-z0-9_:]+\]`)
)

// Results reads the XCTest case lines. A module with a failed case failed; a module with only passed cases passed.
// A build error gives no pass.
func (swiftPM) Results(output []byte) (passed, failed []string) {
	ok, bad := map[string]bool{}, map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(output))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	built := false
	for sc.Scan() {
		line := sc.Text()
		if m := xcCase.FindStringSubmatch(line); m != nil {
			built = true
			if m[2] == "passed" {
				ok[m[1]] = true
			} else {
				bad[m[1]] = true
			}
			continue
		}
		if m := xcIssue.FindStringSubmatch(line); m != nil {
			bad[m[1]] = true
		}
	}
	for m := range bad {
		failed = append(failed, m)
	}
	if built {
		for m := range ok {
			if !bad[m] {
				passed = append(passed, m)
			}
		}
	}
	slices.Sort(passed)
	slices.Sort(failed)
	return passed, failed
}

func firstLine(stderr []byte, err error) string {
	s := strings.TrimSpace(string(stderr))
	if s == "" {
		return err.Error()
	}
	s, _, _ = strings.Cut(s, "\n")
	return s
}
