package testmap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// UnitLedger keeps the unit passes: the home ledger, or the local ledger when home is offline.
type UnitLedger interface {
	UnitPasses(ctx context.Context, keys []string) (map[string]checks.UnitPass, error)
	AddUnitPasses(ctx context.Context, passes []checks.UnitPass) error
}

// Maps is the map store of the selector. Client is the real one.
type Maps interface {
	Map(ctx context.Context, repo string) (checks.TestMap, bool, error)
	Create(ctx context.Context, m checks.TestMap) (checks.TestMap, error)
	PutGraph(ctx context.Context, g checks.TestGraph) error
	AddSuspect(ctx context.Context, repo string, s checks.TestSuspect) error
	PutUnmapped(ctx context.Context, repo string, u checks.TestUnmapped) error
}

// Request is a test command to select for. Dir is the folder of the command and Root the repo root.
// Inputs is the hash of the global inputs of the Verify key (toolchains, locks, links, env). Full runs all units.
type Request struct {
	Dir, Root, Repo, Head, Branch string
	Argv                          []string
	Inputs                        string
	Full                          bool
}

// Outcome is the end of a run with a selection.
type Outcome struct {
	Repo         string
	Passed       bool
	Output       []byte
	Run, Machine string
	At           time.Time
}

// Selector picks the test units that a change needs, from the test map, the build graph and the unit passes.
type Selector struct {
	maps     Maps
	ledger   UnitLedger
	git      Git
	adapters []Adapter
	graphs   *GraphCache
	machine  string
	clock    func() time.Time
	// Log is for the failures that do not stop a selection. nil is slog.Default.
	Log *slog.Logger
}

func NewSelector(maps Maps, ledger UnitLedger, git Git, adapters []Adapter, graphs *GraphCache, machine string, clock func() time.Time) *Selector {
	if clock == nil {
		clock = time.Now
	}
	return &Selector{maps: maps, ledger: ledger, git: git, adapters: adapters, graphs: graphs, machine: machine, clock: clock}
}

func (s *Selector) log() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}

func (s *Selector) adapter(k checks.TestMapKind) Adapter {
	if k == checks.TestMapManual {
		k = checks.TestMapAI
	}
	for _, a := range s.adapters {
		if a.Kind() == k {
			return a
		}
	}
	return nil
}

func off(reason string, a ...any) (checks.VerifySelection, error) {
	return checks.VerifySelection{Mode: checks.SelectOff, Reason: fmt.Sprintf(reason, a...)}, nil
}

// Detect gives a suite for each build system that the files show, with the default rules.
func Detect(adapters []Adapter, files []string) []checks.TestMapSuite {
	var out []checks.TestMapSuite
	for _, a := range adapters {
		for _, root := range a.Detect(files) {
			if len(out) == maxSuites {
				return out
			}
			out = append(out, checks.TestMapSuite{ID: string(a.Kind()) + ":" + root, Kind: a.Kind(), Root: root, Rules: DefaultRules()})
		}
	}
	return out
}

// Select finds the units that req needs. The mode is off when the map cannot select; the reason tells why.
// Only a failure to read the tree is an error.
func (s *Selector) Select(ctx context.Context, req Request) (checks.VerifySelection, error) {
	m, tree, reason, err := s.activeMap(ctx, req)
	if err != nil {
		return checks.VerifySelection{}, err
	}
	if reason != "" {
		return off("%s", reason)
	}
	rel := "."
	if r, err := filepath.Rel(req.Root, req.Dir); err == nil {
		rel = filepath.ToSlash(r)
	}
	suite, ad, match, atRoot := s.suiteAt(m.Suites, rel, req.Argv)
	switch {
	case suite == nil && atRoot:
		return off("The test map cannot select tests for this command.")
	case suite == nil:
		return off("No suite of the test map runs in %s.", rel)
	}
	units, err := s.units(ctx, req, tree, *suite, ad)
	if err != nil {
		return off("%v", err)
	}
	picked := pick(units, match)
	if len(picked) == 0 {
		return off("The command names no test unit of %s.", suite.ID)
	}
	keys, unmapped := unitKeys(tree, req, *suite, units, match.Flags)

	sel := checks.VerifySelection{Suite: suite.ID, Revision: m.Revision, Unmapped: unmapped}
	var ks []string
	for _, u := range picked {
		ks = append(ks, keys[u.Name])
	}
	passes, err := s.ledger.UnitPasses(ctx, ks)
	if err != nil {
		s.log().WarnContext(ctx, "testmap: cannot read the unit passes", "repo", req.Repo, "err", err)
		passes = nil
	}
	states, run, runKeys, newest := unitStates(picked, keys, passes, req.Full)
	sel.Units = states
	switch {
	case req.Full:
		sel.Mode, sel.Argv = checks.SelectFull, slices.Clone(req.Argv)
		return sel, nil
	case len(run) == 0:
		sel.Mode = checks.SelectCached
		sel.Reason = fmt.Sprintf("All %d units passed before; the newest pass is from %s.", len(picked), newest.Machine)
		sel.RunKey = RunKey(req.Argv, ks)
		return sel, nil
	case len(run) == len(picked):
		sel.Mode, sel.Argv = checks.SelectAll, slices.Clone(req.Argv)
	default:
		sel.Mode, sel.Argv = checks.SelectSome, ad.Rewrite(req.Argv, match, run)
	}
	sel.RunKey = RunKey(sel.Argv, runKeys)
	return sel, nil
}

// suiteAt finds the suite in the folder rel that matches argv. atRoot tells if a suite is in that folder.
func (s *Selector) suiteAt(suites []checks.TestMapSuite, rel string, argv []string) (suite *checks.TestMapSuite, ad Adapter, match Match, atRoot bool) {
	for i := range suites {
		st := &suites[i]
		if path.Clean(st.Root) != rel {
			continue
		}
		atRoot = true
		a := s.adapter(st.Kind)
		if a == nil {
			continue
		}
		if mt, ok := matchSuite(a, *st, argv); ok {
			return st, a, mt, true
		}
	}
	return nil, nil, Match{}, atRoot
}

// activeMap gives the map of the repo and the tree of the checkout. It makes the first map of a repo.
// A reason tells why the map cannot select.
func (s *Selector) activeMap(ctx context.Context, req Request) (m checks.TestMap, tree *Tree, reason string, err error) {
	offText := fmt.Sprintf("The test map of %s is off.", req.Repo)
	m, ok, err := s.maps.Map(ctx, req.Repo)
	if err != nil {
		return m, nil, fmt.Sprintf("Cannot read the test map of %s: %v", req.Repo, err), nil
	}
	if ok && m.State != checks.TestMapActive {
		return m, nil, offText, nil
	}
	if tree, err = ReadTree(ctx, s.git, req.Root); err != nil {
		return m, nil, "", err
	}
	if !ok {
		if m, err = s.create(ctx, req.Repo, tree); err != nil {
			return m, nil, err.Error(), nil
		}
	}
	if m.State != checks.TestMapActive {
		return m, nil, offText, nil
	}
	return m, tree, "", nil
}

// unitStates gives the state of each picked unit, the units to run with their keys, and the newest pass.
func unitStates(picked []checks.TestGraphUnit, keys map[string]string, passes map[string]checks.UnitPass, full bool) (
	states []checks.UnitState, run []checks.TestGraphUnit, runKeys []string, newest *checks.UnitPass,
) {
	for _, u := range picked {
		st := checks.UnitState{Name: u.Name, Key: keys[u.Name], State: checks.UnitRun}
		if p, ok := passes[st.Key]; ok {
			at := p.At
			st.PassAt, st.PassMachine = &at, p.Machine
			if !full {
				st.State = checks.UnitCached
			}
			if newest == nil || p.At.After(newest.At) {
				newest = &p
			}
		}
		if st.State == checks.UnitRun {
			run, runKeys = append(run, u), append(runKeys, st.Key)
		}
		states = append(states, st)
	}
	return states, run, runKeys, newest
}

// create makes the map of a repo from the build systems that the tree shows.
func (s *Selector) create(ctx context.Context, repo string, tree *Tree) (checks.TestMap, error) {
	suites := Detect(s.adapters, tree.Files())
	if len(suites) == 0 {
		return checks.TestMap{}, fmt.Errorf("%s has no test map, and no known build system.", repo) //nolint:staticcheck // a person reads the text
	}
	m, err := s.maps.Create(ctx, checks.TestMap{Repo: repo, State: checks.TestMapActive, Suites: suites})
	if err != nil {
		return checks.TestMap{}, fmt.Errorf("Cannot make the test map of %s: %v", repo, err) //nolint:staticcheck // a person reads the text
	}
	return m, nil
}

// Refresh builds the graph of each suite in the checkout at root again, and sends the graphs and the unmapped count to home.
// With no map, it makes one.
func (s *Selector) Refresh(ctx context.Context, repo, root string) (checks.TestMapView, error) {
	tree, err := ReadTree(ctx, s.git, root)
	if err != nil {
		return checks.TestMapView{}, err
	}
	m, ok, err := s.maps.Map(ctx, repo)
	if err != nil {
		return checks.TestMapView{}, err
	}
	if !ok {
		if m, err = s.create(ctx, repo, tree); err != nil {
			return checks.TestMapView{}, err
		}
	}
	head, _ := s.git.Run(ctx, root, "rev-parse", "--verify", "-q", "HEAD")
	req := Request{Root: root, Repo: repo, Head: head}
	v := checks.TestMapView{TestMap: m}
	for _, st := range m.Suites {
		a := s.adapter(st.Kind)
		if a == nil || st.Kind == checks.TestMapAI || st.Kind == checks.TestMapManual {
			continue
		}
		g, err := s.build(ctx, req, tree, st, a, true)
		if err != nil {
			return v, err
		}
		v.Graphs = append(v.Graphs, g)
	}
	u := Unmapped(tree, m, v.Graphs)
	u.Base = head
	v.Unmapped = &u
	if err := s.maps.PutUnmapped(ctx, repo, u); err != nil {
		s.log().DebugContext(ctx, "testmap: home did not take the unmapped count", "repo", repo, "err", err)
	}
	return v, nil
}

// NewestPass gives the time and the machine of the newest unit pass of a selection.
func NewestPass(sel checks.VerifySelection) (time.Time, string) {
	var at time.Time
	machine := ""
	for _, u := range sel.Units {
		if u.PassAt != nil && u.PassAt.After(at) {
			at, machine = *u.PassAt, u.PassMachine
		}
	}
	return at, machine
}

// matchSuite reads argv for one suite. An ai or manual suite matches when argv starts with its command.
func matchSuite(a Adapter, st checks.TestMapSuite, argv []string) (Match, bool) {
	if st.Kind != checks.TestMapAI && st.Kind != checks.TestMapManual {
		return a.Match(argv)
	}
	if len(st.Command) == 0 || len(argv) < len(st.Command) || !slices.Equal(argv[:len(st.Command)], st.Command) {
		return Match{}, false
	}
	return Match{Whole: true, Flags: slices.Clone(argv[len(st.Command):])}, true
}

// pick gives the units that the command names. "x/..." names x and all units below it.
func pick(units []checks.TestGraphUnit, m Match) []checks.TestGraphUnit {
	if m.Whole {
		return units
	}
	var out []checks.TestGraphUnit
	for _, u := range units {
		for _, p := range m.Units {
			prefix, tree := strings.CutSuffix(p, "/...")
			if u.Name == p || p == "..." || tree && (u.Name == prefix || strings.HasPrefix(u.Name, prefix+"/")) {
				out = append(out, u)
				break
			}
		}
	}
	return out
}

// units gives the units of a suite: the graph units for a build system, the map units for an ai or manual suite.
// Paths in the graph reads are from the suite root; the units that units gives have reads from the repo root.
func (s *Selector) units(ctx context.Context, req Request, tree *Tree, st checks.TestMapSuite, a Adapter) ([]checks.TestGraphUnit, error) {
	var out []checks.TestGraphUnit
	if st.Kind != checks.TestMapAI && st.Kind != checks.TestMapManual {
		g, err := s.graph(ctx, req, tree, st, a)
		if err != nil {
			return nil, err
		}
		for _, u := range g.Units {
			out = append(out, fromSuiteRoot(st.Root, u))
		}
	}
	for _, mu := range st.Units {
		i := slices.IndexFunc(out, func(u checks.TestGraphUnit) bool { return u.Name == mu.Name })
		if i < 0 {
			out = append(out, checks.TestGraphUnit{Name: mu.Name, Args: mu.Args})
		}
	}
	return out, nil
}

// fromSuiteRoot gives the unit with its reads from the repo root.
func fromSuiteRoot(root string, u checks.TestGraphUnit) checks.TestGraphUnit {
	u.Reads = slices.Clone(u.Reads)
	for i := range u.Reads {
		u.Reads[i].Path = inRoot(root, u.Reads[i].Path)
	}
	return u
}

// graph gives the graph of a suite from the cache, or builds it when the manifests or the imports changed.
func (s *Selector) graph(ctx context.Context, req Request, tree *Tree, st checks.TestMapSuite, a Adapter) (checks.TestGraph, error) {
	mh := s.manifestHash(tree, st, a)
	dir := filepath.Join(req.Root, filepath.FromSlash(st.Root))
	if g, ok := s.graphs.Get(req.Repo, st.ID, mh); ok {
		changed, err := tree.Changed(ctx, g.Base)
		if err == nil {
			stale, err := a.Stale(ctx, dir, g, fromRoot(st.Root, changed))
			if err == nil && !stale {
				return g, nil
			}
		}
	}
	return s.build(ctx, req, tree, st, a, false)
}

// build reads the graph of a suite and caches it. On the default branch, or with send, it sends the graph to home.
func (s *Selector) build(ctx context.Context, req Request, tree *Tree, st checks.TestMapSuite, a Adapter, send bool) (checks.TestGraph, error) {
	mh := s.manifestHash(tree, st, a)
	dir := filepath.Join(req.Root, filepath.FromSlash(st.Root))
	g, err := a.Build(ctx, dir)
	if err != nil {
		return checks.TestGraph{}, fmt.Errorf("Cannot read the %s graph of %s: %v", a.Kind(), st.ID, err) //nolint:staticcheck // a person reads the text
	}
	if req.Head == "" {
		if h, err := s.git.Run(ctx, req.Root, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
			req.Head = h
		}
	}
	branch := req.Branch
	if branch == "" {
		// A detached HEAD gives "HEAD": no branch.
		if b, err := s.git.Run(ctx, req.Root, "symbolic-ref", "-q", "--short", "HEAD"); err == nil {
			branch = b
		}
	}
	g.Repo, g.Suite, g.Kind, g.Version, g.Base, g.Branch, g.Manifest = req.Repo, st.ID, st.Kind, 1, req.Head, branch, mh
	g.BuiltAt, g.Machine = s.clock().UTC(), s.machine
	if err := s.graphs.Put(g); err != nil {
		s.log().WarnContext(ctx, "testmap: cannot cache the graph", "suite", st.ID, "err", err)
	}
	if send || branch != "" && branch == s.defaultBranch(ctx, req.Root) {
		if err := s.maps.PutGraph(ctx, g); err != nil {
			s.log().DebugContext(ctx, "testmap: home did not take the graph", "suite", st.ID, "err", err)
		}
	}
	return g, nil
}

func (s *Selector) manifestHash(tree *Tree, st checks.TestMapSuite, a Adapter) string {
	var manifests []string
	for _, f := range tree.Files() {
		for _, g := range a.Manifests(st.Root) {
			if MatchGlob(g, f) {
				manifests = append(manifests, f)
				break
			}
		}
	}
	return tree.Hash(nil, manifests)
}

func (s *Selector) defaultBranch(ctx context.Context, root string) string {
	if out, err := s.git.Run(ctx, root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(out, "origin/")
	}
	return "main"
}

// fromRoot gives the paths under root, from root.
func fromRoot(root string, paths []string) []string {
	if root == "." || root == "" {
		return paths
	}
	var out []string
	for _, p := range paths {
		if r, ok := strings.CutPrefix(p, root+"/"); ok {
			out = append(out, r)
		}
	}
	return out
}

// unitKeys gives the key of each unit and the number of unmapped files.
// A unit key covers the global inputs, the suite, the unit, its args, the flags, the files that the unit reads,
// the files of the rules that name it, the files of the "all" rules, and the unmapped files under the suite root.
// A file that only a "none" rule matches is in no key.
func unitKeys(tree *Tree, req Request, st checks.TestMapSuite, units []checks.TestGraphUnit, flags []string) (map[string]string, int) {
	files := unitFiles{own: map[string][]string{}, mapped: map[string]bool{}}
	for _, u := range units {
		read := tree.Expand(u.Reads)
		files.own[u.Name] = read
		for _, f := range read {
			files.mapped[f] = true
		}
	}
	globs := map[string][]string{}
	for _, mu := range st.Units {
		globs[mu.Name] = mu.Globs
	}
	var unmapped []string
	for _, f := range tree.Files() {
		files.addGlobs(globs, f)
		files.addRules(st.Rules, f)
		if !files.mapped[f] && (st.Root == "." || st.Root == "" || strings.HasPrefix(f, st.Root+"/")) {
			unmapped = append(unmapped, f)
		}
	}
	shared := tree.Hash(nil, append(files.all, unmapped...))
	keys := map[string]string{}
	for _, u := range units {
		b, _ := json.Marshal(struct {
			V      int      `json:"v"`
			Inputs string   `json:"inputs"`
			Suite  string   `json:"suite"`
			Unit   string   `json:"unit"`
			Args   []string `json:"args"`
			Flags  []string `json:"flags"`
			Own    string   `json:"own"`
			Shared string   `json:"shared"`
		}{1, req.Inputs, st.ID, u.Name, u.Args, flags, tree.Hash(nil, files.own[u.Name]), shared})
		sum := sha256.Sum256(b)
		keys[u.Name] = hex.EncodeToString(sum[:])
	}
	return keys, len(unmapped)
}

// unitFiles is the files of a suite, by the units that they select.
type unitFiles struct {
	own    map[string][]string // unit name -> its files
	all    []string            // the files that select all units
	mapped map[string]bool
}

// addGlobs gives f to each unit with a glob that matches it.
func (u *unitFiles) addGlobs(globs map[string][]string, f string) {
	for name, gs := range globs {
		if slices.ContainsFunc(gs, func(g string) bool { return MatchGlob(g, f) }) {
			u.own[name] = append(u.own[name], f)
			u.mapped[f] = true
		}
	}
}

// addRules gives f to the units of each rule that matches it.
func (u *unitFiles) addRules(rules []checks.TestMapRule, f string) {
	for _, r := range rules {
		if !MatchGlob(r.Glob, f) {
			continue
		}
		u.mapped[f] = true
		switch r.Target {
		case checks.TargetAll:
			u.all = append(u.all, f)
		case checks.TargetUnits:
			for _, n := range r.Units {
				u.own[n] = append(u.own[n], f)
			}
		}
	}
}

// Unmapped counts the files under the suite roots that no unit reads and no rule matches, by folder.
func Unmapped(tree *Tree, m checks.TestMap, graphs []checks.TestGraph) checks.TestUnmapped {
	dirs := map[string]int{}
	out := checks.TestUnmapped{}
	seen := map[string]bool{}
	for _, st := range m.Suites {
		mapped := readFiles(tree, st, graphs)
		for _, f := range tree.Files() {
			if mapped[f] || seen[f] || st.Root != "." && !strings.HasPrefix(f, st.Root+"/") || named(st, f) {
				continue
			}
			seen[f] = true
			out.Files++
			d, _, _ := strings.Cut(f, "/")
			if d == f {
				d = "."
			} else {
				d += "/"
			}
			dirs[d]++
		}
	}
	out.Dirs = mostFiles(dirs)
	return out
}

// readFiles gives the files that the graph units of the suite read.
func readFiles(tree *Tree, st checks.TestMapSuite, graphs []checks.TestGraph) map[string]bool {
	mapped := map[string]bool{}
	for _, g := range graphs {
		if g.Suite != st.ID {
			continue
		}
		for _, u := range g.Units {
			for _, f := range tree.Expand(fromSuiteRoot(st.Root, u).Reads) {
				mapped[f] = true
			}
		}
	}
	return mapped
}

// named is true when a unit glob or a rule of the suite matches f.
func named(st checks.TestMapSuite, f string) bool {
	match := func(g string) bool { return MatchGlob(g, f) }
	return slices.ContainsFunc(st.Units, func(u checks.TestMapUnit) bool { return slices.ContainsFunc(u.Globs, match) }) ||
		slices.ContainsFunc(st.Rules, func(r checks.TestMapRule) bool { return match(r.Glob) })
}

// mostFiles gives the 20 folders with the most files.
func mostFiles(dirs map[string]int) []checks.TestDirCount {
	out := []checks.TestDirCount{}
	for d, n := range dirs {
		out = append(out, checks.TestDirCount{Dir: d, Files: n})
	}
	slices.SortFunc(out, func(a, b checks.TestDirCount) int {
		if a.Files != b.Files {
			return b.Files - a.Files
		}
		return strings.Compare(a.Dir, b.Dir)
	})
	return out[:min(len(out), 20)]
}

// RunKey is the key of a selected run: the command and the sorted unit keys.
func RunKey(argv, unitKeys []string) string {
	keys := slices.Clone(unitKeys)
	slices.Sort(keys)
	b, _ := json.Marshal(struct {
		V     int      `json:"v"`
		Argv  []string `json:"argv"`
		Units []string `json:"units"`
	}{1, argv, keys})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Done writes the unit passes of a run and marks the suspects. A pass gives a pass for each unit that ran.
// A failure gives passes only for the units that the output names as passed.
// A unit that failed while the ledger had a pass for its key is a suspect: the map missed a file that it reads.
func (s *Selector) Done(ctx context.Context, sel checks.VerifySelection, out Outcome) (checks.VerifySelection, error) {
	var passed, failed map[string]bool
	if !out.Passed {
		passed, failed = s.results(sel, out)
	}
	at := out.At
	if at.IsZero() {
		at = s.clock()
	}
	sel.Units = slices.Clone(sel.Units)
	var passes []checks.UnitPass
	for i := range sel.Units {
		u := &sel.Units[i]
		if u.State != checks.UnitRun {
			continue
		}
		switch {
		case out.Passed || passed[u.Name]:
			u.State = checks.UnitPassed
			passes = append(passes, checks.UnitPass{Key: u.Key, Repo: out.Repo, Suite: sel.Suite, Unit: u.Name, Run: out.Run, Machine: out.Machine, At: at})
		case failed[u.Name] && u.PassAt != nil:
			u.State = checks.UnitSuspect
			if err := s.maps.AddSuspect(ctx, out.Repo, checks.TestSuspect{Suite: sel.Suite, Unit: u.Name, Run: out.Run, At: at}); err != nil {
				s.log().WarnContext(ctx, "testmap: cannot send the suspect", "unit", u.Name, "err", err)
			}
		case failed[u.Name]:
			u.State = checks.UnitFailed
		}
	}
	if len(passes) == 0 {
		return sel, nil
	}
	return sel, s.ledger.AddUnitPasses(ctx, passes)
}

// results reads the output of a failed run. It gives the names of the units that passed and that failed.
func (s *Selector) results(sel checks.VerifySelection, out Outcome) (passed, failed map[string]bool) {
	kind, _, _ := strings.Cut(sel.Suite, ":")
	a := s.adapter(checks.TestMapKind(kind))
	if a == nil {
		return nil, nil
	}
	labels := map[string]string{}
	if g, ok := s.graphs.Newest(out.Repo, sel.Suite); ok {
		for _, u := range g.Units {
			labels[u.Name] = u.Label
		}
	}
	passed, failed = map[string]bool{}, map[string]bool{}
	p, f := a.Results(out.Output)
	for _, r := range p {
		if n := resultUnit(sel.Units, labels, r); n != "" {
			passed[n] = true
		}
	}
	for _, r := range f {
		if n := resultUnit(sel.Units, labels, r); n != "" {
			failed[n] = true
			delete(passed, n)
		}
	}
	return passed, failed
}

// resultUnit finds the unit of a result name: the unit name or the unit label (a Go import path, a crate, a folder).
func resultUnit(units []checks.UnitState, labels map[string]string, r string) string {
	for _, u := range units {
		if u.Name == r || labels[u.Name] == r {
			return u.Name
		}
	}
	return ""
}
