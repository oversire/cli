package planner

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/tracker/work"
)

// The limits of one scan. The contract has the limits of the hubs, the clusters and the globs.
const (
	maxFiles     = 4000
	headBytes    = 16 << 10 // only the head of a file has imports
	maxHubs      = 50
	minImporters = 3
	maxClusters  = 50
	maxGlobs     = 20
)

// Collection area-candidates. Area candidates from the import graph of the repos of one project, made on the Mac.
// The id is the project. Only paths, no code.
//
//contract:store AreaCandidates
type Candidate struct {
	Project string    `json:"project" contract:"minLength=1"`
	At      time.Time `json:"at"`
	// Files or folders that many files import. Core area candidates.
	Hubs []Hub `json:"hubs" contract:"maxItems=50"` // many files import them: core areas
	// Groups of files that import each other. Feature area candidates.
	Clusters []Cluster `json:"clusters" contract:"maxItems=50"` // files that import each other: feature areas
}

//contract:store GraphHub
type Hub struct {
	Glob string `json:"glob" contract:"minLength=1"`
	// The number of files that import it.
	Importers int `json:"importers" contract:"minimum=0"`
}

//contract:store GraphCluster
type Cluster struct {
	Name  string   `json:"name" contract:"ref=suggestion.Area"`
	Globs []string `json:"globs" contract:"maxItems=20 items.minLength=1"`
}

// Areas reads the imports of Swift, Go, TypeScript and JavaScript files. files is the text of each file by its path
// in the repo, and goModule the module of go.mod. The same input gives the same output.
func Areas(files map[string][]byte, goModule string) Candidate {
	g := newGraph(files, goModule)
	hubs := g.hubs()
	return Candidate{Hubs: hubs, Clusters: g.clusters(hubs)}
}

// sources gives the source files that a scan reads, sorted.
func sources(paths []string) []string {
	var out []string
	for _, p := range paths {
		switch path.Ext(p) {
		case ".swift", ".go", ".ts", ".tsx", ".js", ".jsx", ".mjs":
			if !strings.Contains(p, "node_modules/") {
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return out[:min(len(out), maxFiles)]
}

var (
	swiftImport = regexp.MustCompile(`(?m)^\s*(?:@\w+(?:\([^)]*\))?\s+)*import\s+(?:(?:class|struct|enum|protocol|func|var|let|typealias)\s+)?([A-Za-z_][A-Za-z0-9_]*)`)
	goImport    = regexp.MustCompile(`(?m)^\s*import\s+(?:[A-Za-z_.]+\s+)?"([^"]+)"`)
	goBlock     = regexp.MustCompile(`(?s)import\s*\((.*?)\)`)
	goQuoted    = regexp.MustCompile(`"([^"]+)"`)
	jsImports   = []*regexp.Regexp{ //nolint:gochecknoglobals // compiled patterns that no code changes
		regexp.MustCompile(`(?:import|export)\s[^'"]*?from\s*['"]([^'"]+)['"]`),
		regexp.MustCompile(`(?m)^\s*import\s*['"]([^'"]+)['"]`),
		regexp.MustCompile(`(?:require|import)\(\s*['"]([^'"]+)['"]\s*\)`),
	}
	jsExt     = regexp.MustCompile(`\.(js|mjs|jsx)$`)
	camelCase = regexp.MustCompile(`([a-z])([A-Z])`)
)

// imports gives the specs of one file. Swift: module names. Go: package paths. TS and JS: the module text.
func imports(name string, text []byte) []string {
	var out []string
	add := func(re *regexp.Regexp, text []byte) {
		for _, m := range re.FindAllSubmatch(text, -1) {
			out = append(out, string(m[1]))
		}
	}
	switch path.Ext(name) {
	case ".swift":
		add(swiftImport, text)
	case ".go":
		add(goImport, text)
		for _, block := range goBlock.FindAllSubmatch(text, -1) {
			add(goQuoted, block[1])
		}
	default:
		for _, re := range jsImports {
			add(re, text)
		}
	}
	return out
}

// graph is the imports of the source files of one repo. A node is a file, "dir/**" for a Swift module, or
// "dir/*.go" for a Go package.
type graph struct {
	files    map[string]bool
	goModule string
	modules  map[string]string          // Swift module to its folder
	edges    map[string]map[string]bool // file to the nodes that it imports
}

func newGraph(files map[string][]byte, goModule string) *graph {
	names := sources(slices.Collect(maps.Keys(files)))
	g := &graph{files: map[string]bool{}, goModule: goModule, modules: swiftModules(names), edges: map[string]map[string]bool{}}
	for _, name := range names {
		g.files[name] = true
	}
	for _, name := range names {
		for _, spec := range imports(name, files[name]) {
			if node := g.resolve(spec, name); node != "" && node != name {
				if g.edges[name] == nil {
					g.edges[name] = map[string]bool{}
				}
				g.edges[name][node] = true
			}
		}
	}
	return g
}

// swiftModules gives the folder of each module of the SwiftPM layout: Sources/<Module> or Sources/<Group>/<Module>.
func swiftModules(names []string) map[string]string {
	out := map[string]string{}
	for _, name := range names {
		parts := strings.Split(name, "/")
		i := slices.Index(parts, "Sources")
		if path.Ext(name) != ".swift" || i < 0 || len(parts) <= i+2 {
			continue
		}
		module, dir := parts[len(parts)-2], path.Dir(name)
		if old, ok := out[module]; !ok || len(dir) < len(old) {
			out[module] = dir
		}
	}
	return out
}

// resolve gives the node of the spec of the file from, or "" for a module from outside the repo.
func (g *graph) resolve(spec, from string) string {
	switch path.Ext(from) {
	case ".swift":
		if dir, ok := g.modules[spec]; ok {
			return dir + "/**"
		}
	case ".go":
		if g.goModule != "" && (spec == g.goModule || strings.HasPrefix(spec, g.goModule+"/")) {
			return path.Join(strings.Trim(strings.TrimPrefix(spec, g.goModule), "/"), "*.go")
		}
	default:
		if !strings.HasPrefix(spec, ".") {
			return ""
		}
		clean := path.Join(path.Dir(from), spec)
		stem := jsExt.ReplaceAllString(clean, "")
		for _, c := range []string{clean, stem + ".ts", stem + ".tsx", stem + ".js", stem + ".jsx", stem + ".mjs",
			clean + "/index.ts", clean + "/index.js"} {
			if g.files[c] {
				return c
			}
		}
	}
	return ""
}

// hubs gives the top 5 % of the nodes by importers, at least one, each with minImporters or more.
func (g *graph) hubs() []Hub {
	count := map[string]int{}
	for _, targets := range g.edges {
		for t := range targets {
			count[t]++
		}
	}
	out := []Hub{}
	for node, n := range count {
		if n >= minImporters {
			out = append(out, Hub{Glob: node, Importers: n})
		}
	}
	slices.SortFunc(out, func(a, b Hub) int {
		return cmp.Or(cmp.Compare(b.Importers, a.Importers), strings.Compare(a.Glob, b.Glob))
	})
	return out[:min(len(out), max(1, (len(out)+19)/20), maxHubs)]
}

// clusters gives the groups of files that import each other: label propagation on the file graph without the hubs.
func (g *graph) clusters(hubs []Hub) []Cluster {
	near := g.near(hubs)
	nodes := slices.Sorted(maps.Keys(near))
	label := propagate(nodes, near)
	groups := map[string][]string{}
	for _, n := range nodes {
		groups[label[n]] = append(groups[label[n]], n)
	}
	out := []Cluster{}
	for _, group := range groups {
		if len(group) >= 2 {
			out = append(out, Cluster{Name: clusterName(group), Globs: group[:min(len(group), maxGlobs)]})
		}
	}
	slices.SortFunc(out, func(a, b Cluster) int { return strings.Compare(a.Globs[0], b.Globs[0]) })
	return out[:min(len(out), maxClusters)]
}

// near gives the neighbors of each file on the file graph without the hubs, in both directions.
func (g *graph) near(hubs []Hub) map[string]map[string]bool {
	hub := map[string]bool{}
	for _, h := range hubs {
		hub[h.Glob] = true
	}
	near := map[string]map[string]bool{}
	link := func(a, b string) {
		if near[a] == nil {
			near[a] = map[string]bool{}
		}
		near[a][b] = true
	}
	for f, targets := range g.edges {
		for t := range targets {
			if g.files[t] && !hub[t] {
				link(f, t)
				link(t, f)
			}
		}
	}
	return near
}

// propagate gives the label of each node. In each round, a node takes the label that most of its neighbors have.
func propagate(nodes []string, near map[string]map[string]bool) map[string]string {
	label := map[string]string{}
	for _, n := range nodes {
		label[n] = n
	}
	for range 20 {
		moved := false
		for _, n := range nodes {
			count := map[string]int{}
			for m := range near[n] {
				count[label[m]]++
			}
			best := ""
			for _, l := range slices.Sorted(maps.Keys(count)) {
				if count[l] > count[best] {
					best = l
				}
			}
			if count[best] > count[label[n]] {
				label[n], moved = best, true
			}
		}
		if !moved {
			break
		}
	}
	return label
}

// clusterName makes an area name from the last part of the common folder, or from the stem of the first file.
func clusterName(paths []string) string {
	common := strings.Split(paths[0], "/")
	common = common[:len(common)-1]
	for _, p := range paths[1:] {
		parts := strings.Split(p, "/")
		n := 0
		for n < len(common) && n < len(parts)-1 && common[n] == parts[n] {
			n++
		}
		common = common[:n]
	}
	raw, _, _ := strings.Cut(path.Base(paths[0]), ".")
	if len(common) > 0 {
		raw = common[len(common)-1]
	}
	raw = camelCase.ReplaceAllString(strings.ReplaceAll(raw, "_", "-"), "$1-$2")
	if areas := work.CleanAreas([]string{raw}); len(areas) > 0 {
		return areas[0]
	}
	return "area"
}
