package shellcmd

import "testing"

func TestDescribe(t *testing.T) {
	for _, c := range []struct {
		argv  []string
		tool  string
		build bool
	}{
		{[]string{"go", "test", "./..."}, "go test", false},
		{[]string{"/usr/local/go/bin/go", "build", "."}, "go build", true},
		{[]string{"xcodebuild", "-scheme", "A", "build-for-testing"}, "xcodebuild build-for-testing", true},
		{[]string{"npm", "run", "test:unit"}, "npm test:unit", false},
		{[]string{"cargo", "nextest", "run"}, "cargo nextest", false},
		{[]string{"vitest", "run"}, "vitest", false},
		{[]string{"./scripts/run-tests.sh"}, "run-tests.sh", false},
		{[]string{"make", "build"}, "make build", true},
		{nil, "", false},
	} {
		if tool, build := Describe(c.argv); tool != c.tool || build != c.build {
			t.Errorf("%v: got %q %v, want %q %v", c.argv, tool, build, c.tool, c.build)
		}
	}
}

func TestClassify(t *testing.T) {
	for in, want := range map[string]Use{
		"oversire verify -- go test ./...":                     UseVerify,
		"cd x && oversire verify --full -- swift test":         UseVerify,
		"oversire verify stats":                                UseNone,
		"go test ./...":                                        UseLocal,
		"OVERSIRE_VERIFY=off go test ./...":                    UseEscape,
		"env OVERSIRE_VERIFY=off swift test 2>&1 | tail -5":    UseEscape,
		"OVERSIRE_VERIFY=off git status":                       UseNone,
		"git status":                                           UseNone,
		"go test 'unclosed":                                    UseNone,
		"git status && go build ./... && oversire verify -- x": UseLocal,
	} {
		if got := Classify(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestClassifyHookBypass(t *testing.T) {
	for _, in := range []string{
		"git -c core.hooksPath=/dev/null commit -m x",
		"git -c core.hookspath=.git/nohooks push",
		"git -C repo -c core.hooksPath=/dev/null status",
		"git commit --no-verify -m x",
		"git commit -m x --no-verify",
		"git push --no-verify origin main",
		"git push origin main --no-verify",
		"git merge --no-verify topic",
		"git commit -n -m x",
		"git commit -nm x",
		"git commit -an",
		"cd x && git commit -n",
		"OVERSIRE_VERIFY=off git commit --no-verify",
	} {
		if got := Classify(in); got != UseHookBypass {
			t.Errorf("%q: %q", in, got)
		}
	}
	for _, in := range []string{
		"git commit -m x", "git -c user.name=x commit", "git config core.hooksPath", "git commit -am n",
		"git commit -mn", "git push -n", "git status --no-verify", "git rebase --no-verify", "git log -n 3",
		"git commit -m '--no-verify'",
	} {
		if got := Classify(in); got != UseNone {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestIsTestOrBuild(t *testing.T) {
	cases := []struct {
		argv []string
		want bool
	}{
		{[]string{"go", "test", "./..."}, true},
		{[]string{"oversire", "verify", "--", "go", "test", "./..."}, true},
		{[]string{"oversire", "verify", "--", "ls"}, false},
		{[]string{"oversire", "verify", "status"}, false},
		{[]string{"./build.sh"}, true},
		{[]string{"build.sh"}, true},
		{[]string{"ls"}, false},
		{nil, false},
	}
	for _, c := range cases {
		if got := IsTestOrBuild(c.argv); got != c.want {
			t.Errorf("%v: got %v, want %v", c.argv, got, c.want)
		}
	}
}
