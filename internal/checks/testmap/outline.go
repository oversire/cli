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
//
//nolint:gochecknoglobals // a list that no one writes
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
	o.Paths, o.Truncated = shallowest(files, limit)
	for d, n := range counts {
		o.Dirs = append(o.Dirs, checks.TestDirCount{Dir: d, Files: n})
	}
	o.Dirs = largestDirs(o.Dirs)
	o.CICommands = ciCommands(dir, files)
	return o, nil
}

// shallowest gives at most limit paths, those nearest to the root first. It tells if it dropped a path.
func shallowest(files []string, limit int) ([]string, bool) {
	picked := slices.Clone(files)
	if len(picked) <= limit {
		return picked, false
	}
	depth := func(p string) int { return strings.Count(p, "/") }
	slices.SortStableFunc(picked, func(a, b string) int { return depth(a) - depth(b) })
	picked = picked[:limit]
	slices.Sort(picked)
	return picked, true
}

// largestDirs sorts the counts by folder and keeps the folders with the most files.
func largestDirs(dirs []checks.TestDirCount) []checks.TestDirCount {
	byName := func(a, b checks.TestDirCount) int { return strings.Compare(a.Dir, b.Dir) }
	slices.SortFunc(dirs, byName)
	if len(dirs) > outlineDirs {
		slices.SortStableFunc(dirs, func(a, b checks.TestDirCount) int { return b.Files - a.Files })
		dirs = dirs[:outlineDirs]
		slices.SortFunc(dirs, byName)
	}
	return dirs
}

// ciCommands gives the test commands of the CI workflows in files, at most maxCILines.
func ciCommands(dir string, files []string) []string {
	var out []string
	for _, f := range files {
		if strings.HasPrefix(f, ".github/workflows/") && (strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml")) {
			out = append(out, ciTestLines(filepath.Join(dir, filepath.FromSlash(f)))...)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > maxCILines {
		out = out[:maxCILines]
	}
	return out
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
