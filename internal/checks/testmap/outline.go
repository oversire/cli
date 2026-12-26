package testmap

import (
	"bufio"
	"context"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
)

const (
	outlineLimit = 400
	outlineDirs  = 100
	maxCILines   = 50
)

// manifestNames are the build files that the outline always lists.
var manifestNames = []string{"Package.swift", "go.mod", "go.work", "package.json", "pnpm-workspace.yaml", "turbo.json", "Cargo.toml",
	"project.pbxproj", "Makefile", "justfile", "Taskfile.yml", "pyproject.toml", "setup.py", "tox.ini", "build.gradle", "pom.xml",
	"CMakeLists.txt", "Gemfile", "mix.exs", "deno.json"}

// Outline gives the path list of the checkout in dir, for an AI draft: tracked paths (at most limit), folder counts,
// the manifests, and the run lines of the CI workflows that hold "test". It gives no other file text.
func Outline(ctx context.Context, git Git, dir string, limit int) (checks.TestMapOutline, error) {
	if limit <= 0 || limit > outlineLimit {
		limit = outlineLimit
	}
	out, err := git.Run(ctx, dir, "ls-files", "-z")
	if err != nil {
		return checks.TestMapOutline{}, err
	}
	o := checks.TestMapOutline{Paths: []string{}, Dirs: []checks.TestDirCount{}, Manifests: []string{}}
	if h, err := git.Run(ctx, dir, "rev-parse", "HEAD"); err == nil {
		o.Head = h
	}
	var files []string
	counts := map[string]int{}
	for _, f := range strings.Split(out, "\x00") {
		if f == "" {
			continue
		}
		files = append(files, f)
		parts := strings.Split(f, "/")
		for i := 1; i < len(parts) && i <= 2; i++ {
			counts[strings.Join(parts[:i], "/")+"/"]++
		}
		if slices.Contains(manifestNames, path.Base(f)) && !skipPath(f) {
			o.Manifests = append(o.Manifests, f)
		}
	}
	depth := func(p string) int { return strings.Count(p, "/") }
	picked := slices.Clone(files)
	if len(picked) > limit {
		slices.SortStableFunc(picked, func(a, b string) int { return depth(a) - depth(b) })
		picked, o.Truncated = picked[:limit], true
		slices.Sort(picked)
	}
	o.Paths = picked
	for d, n := range counts {
		o.Dirs = append(o.Dirs, checks.TestDirCount{Dir: d, Files: n})
	}
	slices.SortFunc(o.Dirs, func(a, b checks.TestDirCount) int { return strings.Compare(a.Dir, b.Dir) })
	if len(o.Dirs) > outlineDirs {
		slices.SortStableFunc(o.Dirs, func(a, b checks.TestDirCount) int { return b.Files - a.Files })
		o.Dirs = o.Dirs[:outlineDirs]
		slices.SortFunc(o.Dirs, func(a, b checks.TestDirCount) int { return strings.Compare(a.Dir, b.Dir) })
	}
	for _, f := range files {
		if strings.HasPrefix(f, ".github/workflows/") && (strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml")) {
			o.CICommands = append(o.CICommands, ciTestLines(filepath.Join(dir, filepath.FromSlash(f)))...)
		}
	}
	slices.Sort(o.CICommands)
	o.CICommands = slices.Compact(o.CICommands)
	if len(o.CICommands) > maxCILines {
		o.CICommands = o.CICommands[:maxCILines]
	}
	return o, nil
}

// ciTestLines gives the commands of the run steps of a workflow that hold "test". A block (run: |) gives each of its lines.
func ciTestLines(file string) []string {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	block := -1 // the indent of a run block; -1 is no block
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		text := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if block >= 0 {
			if text == "" || indent > block {
				if strings.Contains(text, "test") {
					out = append(out, text)
				}
				continue
			}
			block = -1
		}
		cmd, ok := strings.CutPrefix(strings.TrimPrefix(text, "- "), "run:")
		if !ok {
			continue
		}
		cmd = strings.TrimSpace(cmd)
		switch {
		case cmd == "|" || cmd == ">" || cmd == "|-" || cmd == ">-":
			block = indent
		case strings.Contains(cmd, "test"):
			out = append(out, cmd)
		}
	}
	return out
}
