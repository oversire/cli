package testmap

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/checks"
)

func TestNodeWorkspaces(t *testing.T) {
	build := func(dir string) []checks.TestGraphUnit {
		t.Helper()
		g, err := newNode().Build(context.Background(), "testdata/node/"+dir)
		if err != nil {
			t.Fatal(err)
		}
		return g.Units
	}

	npm := build("npm")
	if len(npm) != 1 || npm[0].Name != "api" || npm[0].Label != "packages/api" || !slices.Equal(npm[0].Deps, []string{"util"}) {
		t.Fatalf("npm = %+v", npm)
	}
	want := []checks.TestRead{{Path: "package-lock.json"}, {Path: "package.json"}, {Path: "packages/api", Deep: true}, {Path: "packages/util", Deep: true}}
	if !reflect.DeepEqual(npm[0].Reads, want) {
		t.Fatalf("npm reads = %+v", npm[0].Reads)
	}

	pnpm := build("pnpm")
	if len(pnpm) != 3 {
		t.Fatalf("pnpm = %+v", pnpm)
	}
	web := pnpm[2]
	if web.Name != "@m/web" || web.Label != "apps/web" || !slices.Equal(web.Deps, []string{"@m/core", "@m/ui"}) {
		t.Fatalf("pnpm web = %+v", web)
	}
	want = []checks.TestRead{{Path: "apps/web", Deep: true}, {Path: "libs/core", Deep: true}, {Path: "libs/ui", Deep: true},
		{Path: "package.json"}, {Path: "pnpm-lock.yaml"}, {Path: "pnpm-workspace.yaml"}}
	if !reflect.DeepEqual(web.Reads, want) {
		t.Fatalf("pnpm web reads = %+v", web.Reads)
	}

	turbo := build("turbo")
	if len(turbo) != 1 || turbo[0].Name != "docs" || !slices.Equal(turbo[0].Deps, []string{"config"}) ||
		!slices.Contains(turbo[0].Reads, checks.TestRead{Path: "turbo.json"}) || !slices.Contains(turbo[0].Reads, checks.TestRead{Path: "yarn.lock"}) {
		t.Fatalf("turbo = %+v", turbo)
	}

	single := build("single")
	if len(single) != 1 || single[0].Name != "solo" || single[0].Reads[0] != (checks.TestRead{Path: ".", Deep: true}) {
		t.Fatalf("single = %+v", single)
	}
}

func TestNodeDetect(t *testing.T) {
	files := []string{"package.json", "pnpm-lock.yaml", "apps/web/package.json", "tools/x/package.json", "tools/x/package-lock.json",
		"node_modules/y/package.json", "node_modules/y/yarn.lock", "other/yarn.lock"}
	if got := newNode().Detect(files); !slices.Equal(got, []string{".", "tools/x"}) {
		t.Fatalf("roots = %v", got)
	}
}

func TestNodeMatch(t *testing.T) {
	n := newNode()
	cases := []struct {
		argv  []string
		whole bool
		units []string
		flags []string
	}{
		{[]string{"npm", "test"}, true, nil, nil},
		{[]string{"npm", "run", "test", "-w", "api", "--workspace=web", "--", "--bail"}, false, []string{"api", "web"}, []string{"--", "--bail"}},
		{[]string{"npm", "test", "--workspaces"}, true, nil, nil},
		{[]string{"pnpm", "-r", "--parallel", "test"}, true, nil, []string{"--parallel"}},
		{[]string{"pnpm", "--filter", "@m/web", "run", "test", "--coverage"}, false, []string{"@m/web"}, []string{"--coverage"}},
		{[]string{"npx", "turbo", "run", "test", "--filter=./apps/web/"}, false, []string{"apps/web"}, nil},
		{[]string{"turbo", "test", "--force"}, true, nil, []string{"--force"}},
		{[]string{"yarn", "workspace", "docs", "test"}, false, []string{"docs"}, nil},
	}
	for _, c := range cases {
		m, ok := n.Match(c.argv)
		if !ok || m.Whole != c.whole || !slices.Equal(m.Units, c.units) || !slices.Equal(m.Flags, c.flags) {
			t.Errorf("%v: %+v %v", c.argv, m, ok)
		}
	}
	for _, argv := range [][]string{
		{"npm", "run", "lint"},
		{"pnpm", "--filter", "@m/web...", "test"},
		{"turbo", "run", "test", "--filter=apps/*"},
		{"turbo", "run", "build", "test"},
		{"npx", "jest"},
		{"yarn", "workspaces", "foreach", "run", "test"},
	} {
		if _, ok := n.Match(argv); ok {
			t.Errorf("%v: match", argv)
		}
	}
}

func TestNodeRewrite(t *testing.T) {
	units := []checks.TestGraphUnit{{Name: "web"}, {Name: "api"}}
	cases := []struct{ argv, want []string }{
		{[]string{"turbo", "run", "test", "--force"}, []string{"turbo", "run", "test", "--filter=api", "--filter=web", "--force"}},
		{[]string{"pnpm", "-r", "--parallel", "test", "--coverage"}, []string{"pnpm", "--filter", "api", "--filter", "web", "--parallel", "run", "test", "--coverage"}},
		{[]string{"npm", "test", "-ws", "--", "--bail"}, []string{"npm", "test", "-w", "api", "-w", "web", "--", "--bail"}},
		{[]string{"yarn", "test"}, []string{"yarn", "test"}},
	}
	for _, c := range cases {
		m, _ := newNode().Match(c.argv)
		if got := newNode().Rewrite(c.argv, m, units); !slices.Equal(got, c.want) {
			t.Errorf("%v: %v", c.argv, got)
		}
	}
	got := newNode().Rewrite([]string{"yarn", "test"}, Match{Whole: true}, units[:1])
	if !slices.Equal(got, []string{"yarn", "workspace", "web", "run", "test"}) {
		t.Errorf("yarn one unit: %v", got)
	}
}

func TestNodeResults(t *testing.T) {
	cases := []struct {
		name, out      string
		passed, failed []string
	}{
		{"turbo", "web:test: PASS a.test.js\napi:test: FAIL b.test.js\napi:test: ERROR: command finished with error\n\n Tasks:    1 successful, 2 total\nFailed:    api#test\n", []string{"web"}, []string{"api"}},
		{"turbo no summary", "web:test: PASS a.test.js\n", nil, nil},
		{"pnpm", "apps/web test$ vitest run\napps/web test: Done\nlibs/ui test: Failed\n", []string{"apps/web"}, []string{"libs/ui"}},
		{"npm", "> api@1.0.0 test\n> node --test\n\n> @m/web@2.0.0 test\n> node --test\nnpm error Lifecycle script `test` failed with error:\nnpm error in workspace: @m/web@2.0.0\n", []string{"api"}, []string{"@m/web"}},
		{"npm unknown error", "> api@1.0.0 test\nnpm error code ENOENT\n", nil, nil},
	}
	for _, c := range cases {
		p, f := newNode().Results([]byte(c.out))
		if !slices.Equal(p, c.passed) || !slices.Equal(f, c.failed) {
			t.Errorf("%s: passed %v failed %v", c.name, p, f)
		}
	}
}
