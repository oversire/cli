package testmap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/checks"
)

// node reads the packages of an npm, pnpm, yarn or Turborepo workspace. Build runs no process.
// A unit is a package with a test script. Name is the package name, Label its folder.
// With workspaces, the test script of the root package runs the whole suite. It is not a unit.
type node struct{}

func newNode() node { return node{} }

//nolint:gochecknoglobals // lists that no one writes
var (
	nodeLocks = []string{"pnpm-lock.yaml", "package-lock.json", "yarn.lock", "bun.lock", "bun.lockb"}
	nodeFiles = append([]string{"package.json", "pnpm-workspace.yaml", "turbo.json", ".npmrc"}, nodeLocks...)
)

func (node) Kind() checks.TestMapKind { return checks.TestMapNode }

// Detect gives the folders with a lock file, pnpm-workspace.yaml or turbo.json. A package without them is part of a workspace.
func (node) Detect(files []string) []string {
	var out []string
	for _, r := range rootsOf(files, append([]string{"pnpm-workspace.yaml", "turbo.json"}, nodeLocks...)...) {
		if !skipPath(r) && slices.Contains(files, inRoot(r, "package.json")) {
			out = append(out, r)
		}
	}
	return out
}

func (node) Manifests(root string) []string {
	out := []string{inRoot(root, "**/package.json")}
	for _, f := range nodeFiles[1:] {
		out = append(out, inRoot(root, f))
	}
	return out
}

type nodePackage struct {
	Name       string          `json:"name"`
	Scripts    map[string]any  `json:"scripts"`
	Workspaces json.RawMessage `json:"workspaces"`
	Deps       map[string]any  `json:"dependencies"`
	DevDeps    map[string]any  `json:"devDependencies"`
	OptDeps    map[string]any  `json:"optionalDependencies"`
}

func readNodePackage(file string) (nodePackage, error) {
	var p nodePackage
	data, err := os.ReadFile(file)
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(data, &p)
}

// workspaces gives the workspace globs of package.json (a list, or yarn's {packages}) and of pnpm-workspace.yaml.
func (p nodePackage) workspaces(dir string) []string {
	var list []string
	if json.Unmarshal(p.Workspaces, &list) != nil {
		var obj struct{ Packages []string }
		if json.Unmarshal(p.Workspaces, &obj) == nil {
			list = obj.Packages
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "pnpm-workspace.yaml")); err == nil {
		list = append(list, pnpmPackages(data)...)
	}
	return list
}

// pnpmPackages reads the list "packages:" of pnpm-workspace.yaml. It reads only the block list form.
func pnpmPackages(data []byte) []string {
	var out []string
	in := false
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "-") {
			in = t == "packages:"
			continue
		}
		if v, ok := strings.CutPrefix(t, "-"); ok && in {
			v, _, _ = strings.Cut(v, " #")
			out = append(out, strings.Trim(strings.TrimSpace(v), `"'`))
		}
	}
	return out
}

func (node) Build(_ context.Context, dir string) (checks.TestGraph, error) {
	g := checks.TestGraph{Kind: checks.TestMapNode}
	root, err := readNodePackage(filepath.Join(dir, "package.json"))
	if err != nil {
		return g, err
	}
	var shared []checks.TestRead
	for _, f := range nodeFiles {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			shared = append(shared, checks.TestRead{Path: f})
		}
	}
	globs := root.workspaces(dir)
	if len(globs) == 0 {
		if _, ok := root.Scripts["test"]; ok {
			name := cmpOr(root.Name, ".")
			g.Units = []checks.TestGraphUnit{{Name: name, Label: ".", Reads: append([]checks.TestRead{{Path: ".", Deep: true}}, shared...)}}
		}
		return g, nil
	}
	ws, err := readNodeWorkspace(dir, globs)
	if err != nil {
		return g, err
	}
	for name, pk := range ws.pkgs {
		if _, ok := pk.Scripts["test"]; ok {
			g.Units = append(g.Units, ws.unit(name, shared))
		}
	}
	slices.SortFunc(g.Units, func(a, b checks.TestGraphUnit) int { return strings.Compare(a.Name, b.Name) })
	return g, nil
}

// nodeWorkspace is the packages of a workspace, by package name.
type nodeWorkspace struct {
	folders map[string]string
	pkgs    map[string]nodePackage
}

// readNodeWorkspace reads the packages below dir that a workspace glob names.
func readNodeWorkspace(dir string, globs []string) (nodeWorkspace, error) {
	ws := nodeWorkspace{folders: map[string]string{}, pkgs: map[string]nodePackage{}}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (skipPath(rel) || strings.HasPrefix(d.Name(), ".") || strings.Count(rel, "/") > 5) {
				return filepath.SkipDir
			}
			return nil
		}
		f := path.Dir(rel)
		if d.Name() != "package.json" || f == "." || !inWorkspace(globs, f) {
			return nil
		}
		pk, err := readNodePackage(p)
		if err != nil || pk.Name == "" {
			return nil
		}
		ws.folders[pk.Name], ws.pkgs[pk.Name] = f, pk
		return nil
	})
	return ws, err
}

// unit gives the test unit of the package name. shared is the reads of the workspace files.
func (ws nodeWorkspace) unit(name string, shared []checks.TestRead) checks.TestGraphUnit {
	seen := map[string]bool{name: true}
	queue := ws.pkgs[name].siblings(ws.pkgs)
	var deps []string
	reads := []checks.TestRead{{Path: ws.folders[name], Deep: true}}
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		if seen[d] {
			continue
		}
		seen[d] = true
		deps = append(deps, d)
		reads = append(reads, checks.TestRead{Path: ws.folders[d], Deep: true})
		queue = append(queue, ws.pkgs[d].siblings(ws.pkgs)...)
	}
	slices.Sort(deps)
	return checks.TestGraphUnit{Name: name, Label: ws.folders[name], Deps: deps, Reads: compactReads(append(reads, shared...))}
}

// siblings gives the workspace packages that p depends on, with any version form (workspace:*, a range, a path).
func (p nodePackage) siblings(pkgs map[string]nodePackage) []string {
	var out []string
	for _, m := range []map[string]any{p.Deps, p.DevDeps, p.OptDeps} {
		for n := range m {
			if _, ok := pkgs[n]; ok {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func inWorkspace(globs []string, folder string) bool {
	in := false
	for _, g := range globs {
		if neg, ok := strings.CutPrefix(g, "!"); ok {
			if MatchGlob(strings.TrimPrefix(neg, "./"), folder) {
				return false
			}
			continue
		}
		if MatchGlob(strings.TrimSuffix(strings.TrimPrefix(g, "./"), "/"), folder) {
			in = true
		}
	}
	return in
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Stale is false: a new package or a new dependency changes a package.json, and that is a manifest.
func (node) Stale(context.Context, string, checks.TestGraph, []string) (bool, error) {
	return false, nil
}

// nodeCmd is a test command in parts. tool: turbo, pnpm, npm or yarn. lead: the words before the tool words.
// units: the packages that the command names. pre: the pnpm options before the script. flags: the other words, in order.
type nodeCmd struct {
	tool  string
	lead  []string
	whole bool
	units []string
	pre   []string
	flags []string
}

func parseNodeTest(argv []string) (nodeCmd, bool) {
	if len(argv) == 0 {
		return nodeCmd{}, false
	}
	words := argv
	var lead []string
	if b := path.Base(words[0]); (b == "npx" || b == "pnpx" || b == "pnpm" || b == "yarn") && len(words) > 1 && words[1] == "turbo" {
		lead, words = words[:1], words[1:]
	} else if b == "npx" || b == "pnpx" {
		return nodeCmd{}, false
	}
	switch path.Base(words[0]) {
	case "turbo":
		return parseTurbo(append(lead, words[0]), words[1:])
	case "pnpm":
		return parsePnpm(words)
	case "npm":
		return parseNpm(words)
	case "yarn":
		return parseYarn(words)
	}
	return nodeCmd{}, false
}

func parseTurbo(lead, rest []string) (nodeCmd, bool) {
	if len(rest) > 0 && rest[0] == "run" {
		rest = rest[1:]
	}
	if len(rest) == 0 || rest[0] != "test" {
		return nodeCmd{}, false
	}
	c := nodeCmd{tool: "turbo", lead: lead, whole: true}
	for i := 1; i < len(rest); i++ {
		w := rest[i]
		if w == "--" {
			c.flags = append(c.flags, rest[i:]...)
			break
		}
		if v, next, ok := flagValue(rest, i, "--filter"); ok {
			c.units, i = append(c.units, v), next
		} else if v, next, ok := flagValue(rest, i, "-F"); ok {
			c.units, i = append(c.units, v), next
		} else if !strings.HasPrefix(w, "-") {
			return nodeCmd{}, false // a second task
		} else {
			c.flags = append(c.flags, w)
		}
	}
	return c.named()
}

func parsePnpm(argv []string) (nodeCmd, bool) {
	c := nodeCmd{tool: "pnpm", lead: argv[:1], whole: true}
	rest := argv[1:]
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		if v, next, ok := flagValue(rest, i, "--filter"); ok {
			c.units, i = append(c.units, v), next
			continue
		}
		if v, next, ok := flagValue(rest, i, "-F"); ok {
			c.units, i = append(c.units, v), next
			continue
		}
		switch {
		case w == "-r" || w == "--recursive" || w == "-w" || w == "--workspace-root":
		case w == "test" || w == "t":
			c.flags = append(c.flags, rest[i+1:]...)
			return c.named()
		case w == "run" && i+1 < len(rest) && rest[i+1] == "test":
			c.flags = append(c.flags, rest[i+2:]...)
			return c.named()
		case strings.HasPrefix(w, "-"):
			c.pre = append(c.pre, w)
		default:
			return nodeCmd{}, false
		}
	}
	return nodeCmd{}, false
}

func parseNpm(argv []string) (nodeCmd, bool) {
	c := nodeCmd{tool: "npm", lead: argv[:1], whole: true}
	rest := argv[1:]
	test := false
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		if w == "--" {
			c.flags = append(c.flags, rest[i:]...)
			break
		}
		if v, next, ok := flagValue(rest, i, "-w"); ok {
			c.units, i = append(c.units, v), next
			continue
		}
		if v, next, ok := flagValue(rest, i, "--workspace"); ok {
			c.units, i = append(c.units, v), next
			continue
		}
		switch n := npmTest(rest[i:]); {
		case !test && n > 0:
			test = true
			i += n - 1
		case w == "-ws" || w == "--workspaces":
		case strings.HasPrefix(w, "-"):
			c.flags = append(c.flags, w)
		default:
			return nodeCmd{}, false
		}
	}
	if !test {
		return nodeCmd{}, false
	}
	return c.named()
}

// npmTest gives the number of words at the start of rest that run the test script.
func npmTest(rest []string) int {
	switch rest[0] {
	case "test", "t", "tst":
		return 1
	case "run", "run-script":
		if len(rest) > 1 && rest[1] == "test" {
			return 2
		}
	}
	return 0
}

func parseYarn(argv []string) (nodeCmd, bool) {
	c := nodeCmd{tool: "yarn", lead: argv[:1], whole: true}
	rest := argv[1:]
	if len(rest) >= 2 && rest[0] == "workspace" {
		c.units, rest = []string{rest[1]}, rest[2:]
	}
	if len(rest) > 0 && rest[0] == "run" {
		rest = rest[1:]
	}
	if len(rest) == 0 || rest[0] != "test" {
		return nodeCmd{}, false
	}
	c.flags = slices.Clone(rest[1:])
	return c.named()
}

// named checks the package names. A pattern filter is not known, so the command does not match.
func (c nodeCmd) named() (nodeCmd, bool) {
	for _, u := range c.units {
		if u == "" || strings.ContainsAny(u, "*{}[]^") || strings.Contains(u, "...") || strings.HasPrefix(u, "!") {
			return nodeCmd{}, false
		}
	}
	if len(c.units) > 0 {
		c.whole = false
		for i, u := range c.units {
			c.units[i] = strings.TrimSuffix(strings.TrimPrefix(u, "./"), "/")
		}
	}
	return c, true
}

// Match takes the test script with turbo, pnpm, npm or yarn. A filter names units by package name or folder.
func (node) Match(argv []string) (Match, bool) {
	c, ok := parseNodeTest(argv)
	if !ok {
		return Match{}, false
	}
	return Match{Whole: c.whole, Units: c.units, Flags: slices.Concat(c.pre, c.flags)}, true
}

// Rewrite names each unit with the filter of the tool. yarn runs one workspace only, so more units keep argv.
func (node) Rewrite(argv []string, _ Match, units []checks.TestGraphUnit) []string {
	c, ok := parseNodeTest(argv)
	if !ok || len(units) == 0 {
		return argv
	}
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = u.Name
	}
	slices.Sort(names)
	out := slices.Clone(c.lead)
	switch c.tool {
	case "turbo":
		out = append(out, "run", "test")
		for _, n := range names {
			out = append(out, "--filter="+n)
		}
	case "pnpm":
		for _, n := range names {
			out = append(out, "--filter", n)
		}
		out = append(append(out, c.pre...), "run", "test")
	case "npm":
		out = append(out, "test")
		for _, n := range names {
			out = append(out, "-w", n)
		}
	case "yarn":
		if len(names) > 1 {
			return argv
		}
		out = append(out, "workspace", names[0], "run", "test")
	}
	return append(out, c.flags...)
}

var (
	turboLine   = regexp.MustCompile(`^(\S+?):test: `)
	turboFailed = regexp.MustCompile(`^\s*Failed:\s+(\S+)#test`)
	turboTasks  = regexp.MustCompile(`^\s*Tasks:\s+\d+ successful, \d+ total`)
	pnpmDone    = regexp.MustCompile(`^(\S+) test: (Done|Failed)`)
	pnpmFirst   = regexp.MustCompile(`ERR_PNPM_RECURSIVE_RUN_FIRST_FAIL\s+(\S+)@[^@\s]+ test`)
	npmHeader   = regexp.MustCompile(`^> (\S+)@[^@\s]+ test$`)
	npmFailed   = regexp.MustCompile(`^npm (?:error|ERR!) (?:in )?workspace:? (\S+)@[^@\s]+`)
	npmError    = regexp.MustCompile(`^npm (?:error|ERR!) `)
)

// Results reads the task lines of turbo, the Done and Failed lines of pnpm, and the script headers of npm.
// pnpm gives folders, the other tools give package names. A failed run that names no package gives no pass.
func (node) Results(output []byte) (passed, failed []string) {
	run := nodeRun{seen: map[string]bool{}, ok: map[string]bool{}, bad: map[string]bool{}}
	sc := bufio.NewScanner(bytes.NewReader(output))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		run.read(sc.Text())
	}
	return run.results()
}

// nodeRun is what the lines of a test run tell, by package.
type nodeRun struct {
	seen, ok, bad          map[string]bool // seen: the package ran, with no result line
	turbo, summary, npmErr bool
}

func (r *nodeRun) read(line string) {
	switch {
	case turboFailed.MatchString(line):
		r.bad[turboFailed.FindStringSubmatch(line)[1]] = true
	case turboTasks.MatchString(line):
		r.summary = true
	case pnpmDone.MatchString(line):
		m := pnpmDone.FindStringSubmatch(line)
		if m[2] == "Done" {
			r.ok[m[1]] = true
		} else {
			r.bad[m[1]] = true
		}
	case pnpmFirst.MatchString(line):
		r.bad[pnpmFirst.FindStringSubmatch(line)[1]] = true
	case npmHeader.MatchString(line):
		r.seen[npmHeader.FindStringSubmatch(line)[1]] = true
	case npmFailed.MatchString(line):
		r.bad[npmFailed.FindStringSubmatch(line)[1]] = true
		r.npmErr = true
	case npmError.MatchString(line):
		r.npmErr = true
	case turboLine.MatchString(line):
		r.turbo = true
		r.seen[turboLine.FindStringSubmatch(line)[1]] = true
	}
}

func (r *nodeRun) results() (passed, failed []string) {
	if r.turbo && r.summary || !r.turbo && (!r.npmErr || len(r.bad) > 0) {
		for n := range r.seen {
			r.ok[n] = true
		}
	}
	for n := range r.bad {
		failed = append(failed, n)
	}
	for n := range r.ok {
		if !r.bad[n] {
			passed = append(passed, n)
		}
	}
	slices.Sort(passed)
	slices.Sort(failed)
	return passed, failed
}
