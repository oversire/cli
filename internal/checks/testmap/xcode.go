package testmap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// xcode reads the test targets of the Xcode projects in the suite root.
// The units are the test targets of the shared schemes and their test plans. Label holds the scheme names.
type xcode struct{ run Runner }

func newXcode(run Runner) xcode { return xcode{run: run} }

func (xcode) Kind() checks.TestMapKind { return checks.TestMapXcode }

func (xcode) Detect(files []string) []string {
	var out []string
	for _, f := range files {
		if proj, ok := strings.CutSuffix(f, "/project.pbxproj"); ok && strings.HasSuffix(proj, ".xcodeproj") && !skipPath(proj) {
			out = append(out, path.Dir(proj))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (xcode) Manifests(root string) []string {
	return []string{
		inRoot(root, "*.xcodeproj/project.pbxproj"),
		inRoot(root, "*.xcodeproj/xcshareddata/"),
		inRoot(root, "*.xcodeproj/project.xcworkspace/xcshareddata/swiftpm/Package.resolved"),
		inRoot(root, "**/*.xctestplan"),
	}
}

// pbxObject holds the fields of the pbxproj objects that the adapter reads.
type pbxObject struct {
	Isa            string   `json:"isa"`
	Name           string   `json:"name"`
	Path           string   `json:"path"`
	SourceTree     string   `json:"sourceTree"`
	Children       []string `json:"children"`
	Targets        []string `json:"targets"`
	MainGroup      string   `json:"mainGroup"`
	ProjectDirPath string   `json:"projectDirPath"`
	ProductType    string   `json:"productType"`
	BuildPhases    []string `json:"buildPhases"`
	Dependencies   []string `json:"dependencies"`
	Target         string   `json:"target"`
	TargetProxy    string   `json:"targetProxy"`
	RemoteID       string   `json:"remoteGlobalIDString"`
	Files          []string `json:"files"`
	FileRef        string   `json:"fileRef"`
	FileType       string   `json:"lastKnownFileType"`
	SyncGroups     []string `json:"fileSystemSynchronizedGroups"`
	Packages       []string `json:"packageProductDependencies"`
	PackageRefs    []string `json:"packageReferences"`
	RelativePath   string   `json:"relativePath"`
}

type pbxProject struct {
	Objects    map[string]pbxObject `json:"objects"`
	RootObject string               `json:"rootObject"`
}

func (a xcode) Build(ctx context.Context, dir string) (checks.TestGraph, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return checks.TestGraph{}, err
	}
	g := checks.TestGraph{Kind: checks.TestMapXcode}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasSuffix(e.Name(), ".xcodeproj") {
			continue
		}
		out, errOut, err := a.run.Run(ctx, "plutil", []string{"-convert", "json", "-o", "-", filepath.Join(dir, e.Name(), "project.pbxproj")}, nil)
		if err != nil {
			return checks.TestGraph{}, fmt.Errorf("plutil: %s", firstLine(errOut, err))
		}
		units, err := xcodeUnits(out, dir, e.Name())
		if err != nil {
			return checks.TestGraph{}, err
		}
		for _, u := range units {
			if !slices.ContainsFunc(g.Units, func(o checks.TestGraphUnit) bool { return o.Name == u.Name }) {
				g.Units = append(g.Units, u)
			}
		}
	}
	slices.SortFunc(g.Units, func(a, b checks.TestGraphUnit) int { return strings.Compare(a.Name, b.Name) })
	return g, nil
}

func isTestBundle(productType string) bool {
	return strings.HasPrefix(productType, "com.apple.product-type.bundle.") && strings.HasSuffix(productType, "-test") ||
		productType == "com.apple.product-type.bundle.ui-testing"
}

// xcodeUnits makes the units of one project from its pbxproj JSON. dir is the suite root, proj the .xcodeproj name.
func xcodeUnits(data []byte, dir, proj string) ([]checks.TestGraphUnit, error) {
	var p pbxProject
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", proj, err)
	}
	o := p.Objects
	root := o[p.RootObject]
	parent := map[string]string{}
	for id, obj := range o {
		for _, c := range obj.Children {
			parent[c] = id
		}
	}
	locs := map[string]string{}
	var loc func(id string) (string, bool)
	loc = func(id string) (string, bool) {
		if l, ok := locs[id]; ok {
			return l, l != ""
		}
		obj := o[id]
		l := ""
		switch obj.SourceTree {
		case "<group>":
			if par, ok := parent[id]; ok {
				if base, ok := loc(par); ok {
					l = path.Join(base, obj.Path)
				}
			} else {
				l = path.Join(".", root.ProjectDirPath, obj.Path)
			}
		case "SOURCE_ROOT":
			l = path.Join(".", root.ProjectDirPath, obj.Path)
		}
		if l != "" && (strings.HasPrefix(l, "..") || path.IsAbs(l)) {
			l = ""
		}
		locs[id] = l
		return l, l != ""
	}
	depTarget := func(id string) string {
		d := o[id]
		if d.Target != "" {
			return d.Target
		}
		return o[d.TargetProxy].RemoteID
	}
	var packages []checks.TestRead
	for _, ref := range root.PackageRefs {
		if r := o[ref]; r.Isa == "XCLocalSwiftPackageReference" {
			if l := path.Join(".", root.ProjectDirPath, r.RelativePath); !strings.HasPrefix(l, "..") {
				packages = append(packages, checks.TestRead{Path: l, Deep: true})
			}
		}
	}
	targetReads := func(id string) []checks.TestRead {
		t := o[id]
		var reads []checks.TestRead
		for _, sg := range t.SyncGroups {
			if l, ok := loc(sg); ok {
				reads = append(reads, checks.TestRead{Path: l, Deep: true})
			}
		}
		for _, ph := range t.BuildPhases {
			for _, bf := range o[ph].Files {
				ref := o[bf].FileRef
				l, ok := loc(ref)
				switch {
				case !ok:
				case o[ref].Isa == "PBXFileReference" && o[ref].FileType != "folder":
					reads = append(reads, checks.TestRead{Path: path.Dir(l)})
				default: // a folder or a variant group
					reads = append(reads, checks.TestRead{Path: l, Deep: true})
				}
			}
		}
		if len(t.Packages) > 0 {
			reads = append(reads, packages...)
		}
		return reads
	}

	members := xcodeSchemes(dir, proj)
	var units []checks.TestGraphUnit
	for _, id := range root.Targets {
		t := o[id]
		if !isTestBundle(t.ProductType) {
			continue
		}
		schemes, in := members[t.Name]
		if len(members) > 0 && !in {
			continue
		}
		seen := map[string]bool{id: true}
		queue := slices.Clone(t.Dependencies)
		var deps []string
		reads := targetReads(id)
		for len(queue) > 0 {
			d := depTarget(queue[0])
			queue = queue[1:]
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			deps = append(deps, o[d].Name)
			reads = append(reads, targetReads(d)...)
			queue = append(queue, o[d].Dependencies...)
		}
		reads = append(reads,
			checks.TestRead{Path: proj + "/project.pbxproj"},
			checks.TestRead{Path: proj + "/xcshareddata", Deep: true},
			checks.TestRead{Path: proj + "/project.xcworkspace/xcshareddata/swiftpm/Package.resolved"})
		for _, plan := range schemes.plans {
			reads = append(reads, checks.TestRead{Path: plan})
		}
		slices.Sort(deps)
		units = append(units, checks.TestGraphUnit{Name: t.Name, Label: strings.Join(schemes.names, ","), Deps: deps, Reads: compactReads(reads)})
	}
	return units, nil
}

// compactReads sorts the reads and drops the copies.
func compactReads(reads []checks.TestRead) []checks.TestRead {
	slices.SortFunc(reads, func(a, b checks.TestRead) int {
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		if a.Deep == b.Deep {
			return 0
		}
		if a.Deep {
			return 1
		}
		return -1
	})
	return slices.Compact(reads)
}

type xcScheme struct {
	TestAction struct {
		Plans []struct {
			Reference string `xml:"reference,attr"`
		} `xml:"TestPlans>TestPlanReference"`
		Testables []struct {
			Skipped string `xml:"skipped,attr"`
			Ref     struct {
				Name string `xml:"BlueprintName,attr"`
			} `xml:"BuildableReference"`
		} `xml:"Testables>TestableReference"`
	} `xml:"TestAction"`
}

type xcTestPlan struct {
	TestTargets []struct {
		Enabled *bool `json:"enabled"`
		Target  struct {
			Name string `json:"name"`
		} `json:"target"`
	} `json:"testTargets"`
}

type schemeSet struct {
	names []string // the schemes that run the target
	plans []string // the test plans that name the target, from the suite root
}

// xcodeSchemes reads the shared schemes of proj and their test plans. It gives the schemes and plans of each test target.
// No shared scheme gives an empty map: then all test targets are units.
func xcodeSchemes(dir, proj string) map[string]schemeSet {
	out := map[string]schemeSet{}
	files, _ := filepath.Glob(filepath.Join(dir, proj, "xcshareddata", "xcschemes", "*.xcscheme"))
	slices.Sort(files)
	add := func(target, scheme, plan string) {
		s := out[target]
		if !slices.Contains(s.names, scheme) {
			s.names = append(s.names, scheme)
		}
		if plan != "" && !slices.Contains(s.plans, plan) {
			s.plans = append(s.plans, plan)
		}
		out[target] = s
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var s xcScheme
		if xml.Unmarshal(data, &s) != nil {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(f), ".xcscheme")
		for _, t := range s.TestAction.Testables {
			if t.Skipped != "YES" && t.Ref.Name != "" {
				add(t.Ref.Name, name, "")
			}
		}
		for _, pr := range s.TestAction.Plans {
			rel, ok := strings.CutPrefix(pr.Reference, "container:")
			if !ok {
				continue
			}
			rel = path.Clean(rel)
			data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil || strings.HasPrefix(rel, "..") {
				continue
			}
			var plan xcTestPlan
			if json.Unmarshal(data, &plan) != nil {
				continue
			}
			for _, t := range plan.TestTargets {
				if t.Enabled == nil || *t.Enabled {
					add(t.Target.Name, name, rel)
				}
			}
		}
	}
	return out
}

// Stale is false: a new target or file changes the pbxproj, and a synchronized folder is a deep read.
func (xcode) Stale(context.Context, string, checks.TestGraph, []string) (bool, error) {
	return false, nil
}

// Match takes xcodebuild test with no -only-testing or -skip-testing. The scheme and the other options go into the key.
func (xcode) Match(argv []string) (Match, bool) {
	if len(argv) < 2 || path.Base(argv[0]) != "xcodebuild" {
		return Match{}, false
	}
	test := false
	m := Match{Whole: true}
	for _, a := range argv[1:] {
		switch {
		case a == "test" || a == "test-without-building":
			test = true
		case strings.HasPrefix(a, "-only-testing") || strings.HasPrefix(a, "-skip-testing") || a == "-xctestrun":
			return Match{}, false
		}
		m.Flags = append(m.Flags, a)
	}
	if !test {
		return Match{}, false
	}
	return m, true
}

// Rewrite adds -only-testing for each unit of the scheme in argv. A unit that the scheme does not run is left out.
func (xcode) Rewrite(argv []string, _ Match, units []checks.TestGraphUnit) []string {
	scheme := ""
	for i := 1; i < len(argv); i++ {
		if v, next, ok := flagValue(argv, i, "-scheme"); ok {
			scheme, i = v, next
		}
	}
	var only []string
	for _, u := range units {
		if scheme == "" || u.Label == "" || slices.Contains(strings.Split(u.Label, ","), scheme) {
			only = append(only, "-only-testing:"+u.Name)
		}
	}
	if len(only) == 0 {
		return argv
	}
	slices.Sort(only)
	return append(slices.Clone(argv), only...)
}

var (
	xcSuite  = regexp.MustCompile(`^Test Suite '([^']+)\.xctest' (passed|failed)`)
	xcFailed = regexp.MustCompile(`\*\* (TEST|BUILD|TEST BUILD) FAILED \*\*`)
)

// Results reads the Test Suite '<Target>.xctest' lines. A failed run with no failed suite line gives no pass.
func (xcode) Results(output []byte) (passed, failed []string) {
	ok, bad := map[string]bool{}, map[string]bool{}
	runFailed := false
	sc := bufio.NewScanner(bytes.NewReader(output))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := xcSuite.FindStringSubmatch(line); m != nil {
			if m[2] == "passed" {
				ok[m[1]] = true
			} else {
				bad[m[1]] = true
			}
		} else if xcFailed.MatchString(line) {
			runFailed = true
		}
	}
	for t := range bad {
		failed = append(failed, t)
	}
	if !runFailed || len(bad) > 0 {
		for t := range ok {
			if !bad[t] {
				passed = append(passed, t)
			}
		}
	}
	slices.Sort(passed)
	slices.Sort(failed)
	return passed, failed
}
