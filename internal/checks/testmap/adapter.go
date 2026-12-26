package testmap

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
)

// Runner runs a child process. proc.Local is the real one.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

// Match is what an adapter reads from a test command. Whole: the command runs all units.
// Units: the units that the command names. Flags: the words that change what the units do; they go into each key.
type Match struct {
	Whole bool
	Units []string
	Flags []string
}

// Adapter reads the test units of one build system.
// Paths in a graph and in the argument changed are from the suite root. The selector adds the root.
type Adapter interface {
	Kind() checks.TestMapKind
	// Detect gives the suite roots from the file list of the repo.
	Detect(files []string) []string
	// Manifests gives the globs, from the repo root, whose change makes the graph of the suite at root stale.
	Manifests(root string) []string
	// Build reads the graph of the suite in dir. It sets Units, Imports and Kind; the selector sets the rest.
	Build(ctx context.Context, dir string) (checks.TestGraph, error)
	// Stale tells if a change in the files changed (from the suite root) needs a new graph, when the manifests are the same.
	Stale(ctx context.Context, dir string, g checks.TestGraph, changed []string) (bool, error)
	// Match reads the test command. ok is false for a command that the adapter cannot select tests for.
	Match(argv []string) (Match, bool)
	// Rewrite gives the command that runs only units.
	Rewrite(argv []string, m Match, units []checks.TestGraphUnit) []string
	// Results reads the output of a run and gives the units that passed and failed.
	Results(output []byte) (passed, failed []string)
}

// Adapters gives the adapters of the build systems. aiSuite serves the ai and manual suites; Detect finds no suite for it.
func Adapters(run Runner) []Adapter {
	return []Adapter{newSwiftPM(run), newGoList(run), newXcode(run), newNode(), newCargo(run), aiSuite{}}
}

// rootsOf gives the folders of the files with the base name name. The root is ".".
func rootsOf(files []string, names ...string) []string {
	var out []string
	for _, f := range files {
		if slices.Contains(names, path.Base(f)) {
			out = append(out, path.Dir(f))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// inRoot gives the glob or path p from the repo root for a suite at root.
func inRoot(root, p string) string {
	if root == "." || root == "" {
		return p
	}
	return root + "/" + p
}

// skipPath is true for folders that hold no suite and no source of the repo: vendored files, built files and test data.
func skipPath(p string) bool {
	for _, part := range strings.Split(p, "/") {
		switch part {
		case "node_modules", "vendor", ".build", "build", "target", "dist", "DerivedData", "Pods", ".git", "testdata":
			return true
		}
	}
	return false
}

// flagValue reads the flag name at args[i] in the forms "name value" and "name=value". next is the index of the last word that it read.
func flagValue(args []string, i int, name string) (value string, next int, ok bool) {
	a := args[i]
	if a == name && i+1 < len(args) {
		return args[i+1], i + 1, true
	}
	if v, ok := strings.CutPrefix(a, name+"="); ok {
		return v, i, true
	}
	return "", i, false
}
