package testmap

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/checks"
)

// cannedRunner gives a recorded output for each program and keeps the calls.
type cannedRunner struct {
	out   map[string][]byte
	calls [][]string
}

func (r *cannedRunner) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	r.calls = append(r.calls, append([]string{exe}, args...))
	return r.out[exe], nil, nil
}

func TestXcodeBuild(t *testing.T) {
	data, err := os.ReadFile("testdata/xcode/pbxproj.json")
	if err != nil {
		t.Fatal(err)
	}
	run := &cannedRunner{out: map[string][]byte{"plutil": data}}
	g, err := newXcode(run).Build(context.Background(), "testdata/xcode")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.calls) != 1 || run.calls[0][0] != "plutil" || run.calls[0][len(run.calls[0])-1] != filepath.Join("testdata", "xcode", "App.xcodeproj", "project.pbxproj") {
		t.Fatalf("calls = %v", run.calls)
	}
	if len(g.Units) != 2 {
		t.Fatalf("units = %+v", g.Units)
	}
	app, ui := g.Units[0], g.Units[1]
	if app.Name != "AppTests" || app.Label != "App,Fast" || ui.Name != "UITests" || ui.Label != "App" {
		t.Fatalf("names = %s %q, %s %q", app.Name, app.Label, ui.Name, ui.Label)
	}
	if !reflect.DeepEqual(app.Deps, []string{"App", "Core"}) {
		t.Fatalf("deps = %v", app.Deps)
	}
	want := []checks.TestRead{
		{Path: "App"},
		{Path: "App.xcodeproj/project.pbxproj"},
		{Path: "App.xcodeproj/project.xcworkspace/xcshareddata/swiftpm/Package.resolved"},
		{Path: "App.xcodeproj/xcshareddata", Deep: true},
		{Path: "App.xctestplan"},
		{Path: "App/Views"},
		{Path: "AppTests", Deep: true},
		{Path: "Core", Deep: true},
		{Path: "Packages/Kit", Deep: true},
	}
	if !reflect.DeepEqual(app.Reads, want) {
		t.Fatalf("reads =\n%+v\nwant\n%+v", app.Reads, want)
	}
}

func TestXcodeDetect(t *testing.T) {
	got := newXcode(nil).Detect([]string{"App.xcodeproj/project.pbxproj", "mac/Tool.xcodeproj/project.pbxproj", "Pods/Pods.xcodeproj/project.pbxproj", "README.md"})
	if !reflect.DeepEqual(got, []string{".", "mac"}) {
		t.Fatalf("roots = %v", got)
	}
}

func TestXcodeMatch(t *testing.T) {
	x := newXcode(nil)
	m, ok := x.Match([]string{"xcodebuild", "-scheme", "App", "-destination", "platform=macOS", "test"})
	if !ok || !m.Whole || len(m.Flags) != 5 {
		t.Fatalf("match = %+v %v", m, ok)
	}
	for _, argv := range [][]string{
		{"xcodebuild", "-scheme", "App", "build"},
		{"xcodebuild", "-scheme", "App", "test", "-only-testing:AppTests"},
		{"xcodebuild", "test", "-skip-testing", "UITests"},
		{"swift", "test"},
	} {
		if _, ok := x.Match(argv); ok {
			t.Errorf("%v: match", argv)
		}
	}
}

func TestXcodeRewrite(t *testing.T) {
	units := []checks.TestGraphUnit{{Name: "UITests", Label: "App"}, {Name: "AppTests", Label: "App,Fast"}}
	argv := []string{"xcodebuild", "-scheme", "App", "test"}
	got := newXcode(nil).Rewrite(argv, Match{Whole: true}, units)
	want := []string{"xcodebuild", "-scheme", "App", "test", "-only-testing:AppTests", "-only-testing:UITests"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rewrite = %v", got)
	}
	got = newXcode(nil).Rewrite([]string{"xcodebuild", "-scheme", "Fast", "test"}, Match{Whole: true}, units)
	if !slices.Equal(got, []string{"xcodebuild", "-scheme", "Fast", "test", "-only-testing:AppTests"}) {
		t.Fatalf("rewrite Fast = %v", got)
	}
}

func TestXcodeResults(t *testing.T) {
	out := []byte(`Test Suite 'All tests' started at 2026-12-03 10:00:00.000.
Test Suite 'AppTests.xctest' started at 2026-12-03 10:00:00.000.
Test Suite 'AppTests.xctest' passed at 2026-12-03 10:00:01.000.
Test Suite 'UITests.xctest' failed at 2026-12-03 10:00:02.000.
** TEST FAILED **
`)
	p, f := newXcode(nil).Results(out)
	if !slices.Equal(p, []string{"AppTests"}) || !slices.Equal(f, []string{"UITests"}) {
		t.Fatalf("passed %v failed %v", p, f)
	}
	p, f = newXcode(nil).Results([]byte("Test Suite 'AppTests.xctest' passed at x\n** TEST FAILED **\n"))
	if len(p) != 0 || len(f) != 0 {
		t.Fatalf("a failed run with no failed suite: passed %v failed %v", p, f)
	}
}
