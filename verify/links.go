package verify

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	goReplace  = regexp.MustCompile(`=>\s*("?)([^\s"]+)`)
	swiftLocal = regexp.MustCompile(`\.package\([^)]*?path:\s*"([^"]+)"`)
)

// Links gives the paths of the linked repos outside dir: the local replace, use, file:, link: and path: entries.
// The paths are absolute and sorted. A file that is missing gives no link.
func Links(dir string) ([]string, error) {
	set := map[string]bool{}
	add := func(p string) {
		if p == "" {
			return
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		p = filepath.Clean(p)
		if rel, err := filepath.Rel(dir, p); err == nil && (rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return
		}
		set[p] = true
	}
	if f, err := os.Open(filepath.Join(dir, "go.mod")); err == nil {
		goModLinks(f, add)
		f.Close()
	}
	if f, err := os.Open(filepath.Join(dir, "go.work")); err == nil {
		goWorkLinks(f, add)
		f.Close()
	}
	if b, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		packageLinks(b, add)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "Package.swift")); err == nil {
		for _, m := range swiftLocal.FindAllStringSubmatch(string(b), -1) {
			add(m[1])
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}

func localPath(p string) bool {
	return strings.HasPrefix(p, ".") || filepath.IsAbs(p)
}

func goModLinks(f *os.File, add func(string)) {
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "//")
		if m := goReplace.FindStringSubmatch(line); m != nil && localPath(m[2]) {
			add(m[2])
		}
	}
}

// goWorkLinks reads `use ../x` and `use ( ... )`, and the replace lines.
func goWorkLinks(f *os.File, add func(string)) {
	sc := bufio.NewScanner(f)
	inUse := false
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), "//")
		line = strings.TrimSpace(line)
		switch {
		case inUse && line == ")":
			inUse = false
		case inUse:
			add(strings.Trim(line, `"`))
		case line == "use (":
			inUse = true
		case strings.HasPrefix(line, "use "):
			add(strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "use ")), `"`))
		default:
			if m := goReplace.FindStringSubmatch(line); m != nil && localPath(m[2]) {
				add(m[2])
			}
		}
	}
}

func packageLinks(b []byte, add func(string)) {
	var pkg map[string]json.RawMessage
	if json.Unmarshal(b, &pkg) != nil {
		return
	}
	for _, field := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
		var deps map[string]string
		if json.Unmarshal(pkg[field], &deps) != nil {
			continue
		}
		for _, v := range deps {
			for _, prefix := range []string{"file:", "link:"} {
				if p, ok := strings.CutPrefix(v, prefix); ok {
					add(p)
				}
			}
		}
	}
}
