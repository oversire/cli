package approve

import (
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/session"
)

var testEnv = Env{Cwd: "/x/.wt/t1/cli", Root: "/x/.wt/t1", Home: "/Users/u", TmpDir: "/var/folders/ab/T"}

func TestAnalyze(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		env    Env
		cmds   int // 0: not checked
		groups []session.AskGroup
		unsure string // substring
		tests  bool
	}{
		{name: "chain", in: "a && b || c; d | e", cmds: 5},
		{name: "scratch var", in: "D=/private/tmp/claude-1/x && rm -f $D/*.png", cmds: 1},
		{name: "unknown var", in: "rm -f $D/*.png", unsure: "variable $D", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "outside root", in: "rm -rf ../other", env: Env{Cwd: "/x/.wt/t1", Root: "/x/.wt/t1"}, groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "inside root", in: "rm -rf node_modules"},
		{name: "bash -c", in: "bash -c 'git push'", groups: []session.AskGroup{session.GroupPush}},
		{name: "wrappers", in: "env FOO=1 timeout 5 git push", groups: []session.AskGroup{session.GroupPush}},
		{name: "subst", in: "echo $(git rev-parse HEAD)", cmds: 2},
		{name: "subst program", in: "$(which rm) x", unsure: "program"},
		{name: "eval", in: `eval "$X"`, unsure: "eval"},
		{name: "cd outside", in: "cd /tmp && rm a", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "env file", in: "cat .env.local", groups: []session.AskGroup{session.GroupSecrets}},
		{name: "env redirect", in: "echo x > .env", groups: []session.AskGroup{session.GroupSecrets}},
		{name: "keychain", in: "security find-generic-password -s x", groups: []session.AskGroup{session.GroupSecrets}},
		{name: "sudo", in: "sudo ls", groups: []session.AskGroup{session.GroupSystem}},
		{name: "reset hard", in: "git reset --hard", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "clean", in: "git clean -fd", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "git -C push", in: "git -C /x push origin main", groups: []session.AskGroup{session.GroupPush}},
		{name: "pr merge", in: "gh pr merge 3", groups: []session.AskGroup{session.GroupMerge}},
		{name: "review merge", in: "oversire review merge", groups: []session.AskGroup{session.GroupMerge}},
		{name: "item delete", in: "oversire item delete OVERSIRE-12", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "terraform", in: "terraform apply", groups: []session.AskGroup{session.GroupDeploy}},
		{name: "npx wrangler", in: "npx wrangler deploy", groups: []session.AskGroup{session.GroupDeploy}},
		{name: "publish", in: "npm publish", groups: []session.AskGroup{session.GroupPush}},
		{name: "parse", in: "'unterminated", unsure: "parse"},
		{name: "verify", in: "oversire verify -- swift test", tests: true},
		{name: "tests with cd", in: "cd /x && go test ./... 2>&1 | tail -5", tests: true},
		{name: "function", in: "f() { rm -rf /; }", unsure: "syntax"},
		{name: "process subst", in: "diff <(ls) b", unsure: "process"},
		{name: "heredoc subst", in: "cat <<EOF\n$(git push)\nEOF", groups: []session.AskGroup{session.GroupPush}},
		{name: "quoted heredoc", in: "cat <<'EOF'\n$(git push)\nEOF"},
		{name: "xargs rm", in: "ls | xargs rm", unsure: "xargs"},
		{name: "unset in branch", in: "if x; then D=/tmp/claude-1/a; fi; rm -rf $D/y", unsure: "variable $D", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "glob under tmp", in: "rm -rf /tmp/claude-501/*", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "dotdot after glob", in: "rm -rf /x/.wt/t1/*/../../..", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "root itself", in: "rm -rf /x/.wt/t1", groups: []session.AskGroup{session.GroupDeleteWork}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := c.env
			if env.Cwd == "" {
				env = testEnv
			}
			a := Analyze(c.in, env)
			if c.cmds > 0 && len(a.Commands) != c.cmds {
				t.Errorf("commands: got %d %v, want %d", len(a.Commands), a.Commands, c.cmds)
			}
			if !slices.Equal(a.Groups, c.groups) {
				t.Errorf("groups: got %v, want %v", a.Groups, c.groups)
			}
			if (c.unsure == "") != (a.Unsure == "") || !strings.Contains(a.Unsure, c.unsure) {
				t.Errorf("unsure: got %q, want %q", a.Unsure, c.unsure)
			}
			if c.tests && !a.TestsOnly {
				t.Error("want TestsOnly")
			}
		})
	}
}

func TestAnalyzeNotTestsOnly(t *testing.T) {
	for _, in := range []string{"go test ./... && rm x", "ls", "python3 x.py"} {
		if Analyze(in, testEnv).TestsOnly {
			t.Errorf("%q: TestsOnly", in)
		}
	}
}

func TestAnalyzeDepth(t *testing.T) {
	if a := Analyze(`bash -c "bash -c 'bash -c \"bash -c true\"'"`, testEnv); a.Unsure == "" {
		t.Error("depth 4 is sure")
	}
	if a := Analyze(`bash -c "bash -c 'git push'"`, testEnv); a.Unsure != "" || len(a.Groups) != 1 {
		t.Errorf("depth 2: %+v", a)
	}
}

// The command that started the epic.
func TestAnalyzeEpicExample(t *testing.T) {
	in := "cd /x/.wt/oversire-844/oversire && python3 - <<'EOF'\nimport os\nos.system('rm -rf /')\nEOF\n" +
		"CONFIG=debug NO_RESTART=1 ./build.sh > /private/tmp/claude-501/s/1/scratchpad/build.log 2>&1; echo rc=$?; " +
		"D=/private/tmp/claude-501/s/1/scratchpad/epic/shots && rm -f $D/*.png && OverSire.app/Contents/MacOS/oversire --uishots $D a b > /private/tmp/claude-501/s/1/scratchpad/shots.log 2>&1"
	env := Env{Cwd: "/x/.wt/oversire-844/oversire", Root: "/x/.wt/oversire-844"}
	a := Analyze(in, env)
	if a.Unsure != "" || len(a.Groups) != 0 {
		t.Fatalf("got %+v", a)
	}
}

func BenchmarkAnalyze(b *testing.B) {
	in := strings.Repeat("cd /x/.wt/t1/cli && go test ./... 2>&1 | tail -5; echo rc=$?\n", 30)
	for b.Loop() {
		Analyze(in, testEnv)
	}
}
