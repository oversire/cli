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

// A line that sets a variable: the check reads the value that the shell has, or it reads no value.
func TestAnalyzeVariables(t *testing.T) {
	const s = "/private/tmp/claude-1/a" // a scratch folder, so a delete in it is safe
	type row struct {
		in   string
		safe bool // sure, and no group
	}
	cases := map[string][]row{
		"empty and index assignments": {
			{"IFS= read -r x; rm -rf $TMPDIR/y", true},
			{"X= ls; rm -rf $TMPDIR/y", true},
			{"a[1]=2; rm -rf $TMPDIR/y", true},
			{"X= bash -c 'rm -rf $X/x/.wt/t1/build'", true},
			{"export TMPDIR; rm -rf $TMPDIR/y", true},
			{"export TMPDIR=; rm -rf $TMPDIR/y", false},
			{"X=; git $X push", false},
			{"X=; $X git push", false},
			{"X=; D=/etc $X; rm -rf $D/y", false},
			{`X=; git "$X" status`, true},
		},
		"unknown value": {
			{"rm -rf $TMPDIR/y", true},
			{"TMPDIR=$(x); rm -rf $TMPDIR/y", false},
			{"TMPDIR=$(x) bash -c 'rm -rf $TMPDIR/y'", false},
			{"TMPDIR+=/..; rm -rf $TMPDIR/y", false},
			{"TMPDIR[0]=/; rm -rf $TMPDIR/y", false},
			{"TMPDIR=(/); rm -rf $TMPDIR/y", false},
			{"unset TMPDIR; rm -rf $TMPDIR/y", false},
			{"unset -v TMPDIR; bash -c 'rm -rf $TMPDIR/y'", false},
		},
		"builtins that set a variable": {
			{"read TMPDIR; rm -rf $TMPDIR/y", false},
			{"read -r a TMPDIR <<<'x /'; rm -rf $TMPDIR/y", false},
			{"read -raTMPDIR; rm -rf $TMPDIR/y", false},
			{`REPLY=` + s + `; read; rm -rf $REPLY/y`, false},
			{"mapfile TMPDIR; rm -rf $TMPDIR/y", false},
			{"readarray -t TMPDIR; rm -rf $TMPDIR/y", false},
			{"getopts a TMPDIR; rm -rf $TMPDIR/y", false},
			{"printf -v TMPDIR /; rm -rf $TMPDIR/y", false},
			{"printf -vTMPDIR /; rm -rf $TMPDIR/y", false},
			{`printf -v "$n" /; ls`, false},
			{"wait -n -p TMPDIR; rm -rf $TMPDIR/y", false},
			{"exec {TMPDIR}>f; rm -rf $TMPDIR/y", false},
			{"command read TMPDIR; rm -rf $TMPDIR/y", false},
			{"print -v TMPDIR /; rm -rf $TMPDIR/y", false},
			{"integer TMPDIR=0; rm -rf $TMPDIR/y", false},
			{"mapfile -C x -c 1 a", false},
			{"while read -r f; do echo $f; done; rm -rf $TMPDIR/y", true},
		},
		"declarations": {
			{"export D=" + s + "; bash -c 'rm -rf $D/y'", true},
			{`export "D=` + s + `"; rm -rf $D/y`, true},
			{`export "TMPDIR="; rm -rf $TMPDIR/y`, false},
			{`declare "TMPDIR=/"; rm -rf $TMPDIR/y`, false},
			{`export $(cat f); rm -rf $TMPDIR/y`, false},
			{"builtin export TMPDIR=/; rm -rf $TMPDIR/y", false},
			{"local HOME=" + s + "; rm -rf $HOME/y", false},
			{"readonly D=/etc; D=" + s + "\nrm -rf $D/y", false},
			{"declare -n r=TMPDIR; r=/; rm -rf $TMPDIR/y", false},
			{"declare -i TMPDIR; rm -rf $TMPDIR/y", false},
			{"TMPDIR=" + s + " export X; rm -rf $TMPDIR/y", false},
		},
		"arithmetic and default values": {
			{"((TMPDIR=0)); rm -rf $TMPDIR/y", false},
			{"((TMPDIR++)); rm -rf $TMPDIR/y", false},
			{"let TMPDIR=0; rm -rf $TMPDIR/y", false},
			{`let "TMPDIR=0"; rm -rf $TMPDIR/y`, false},
			{"echo $((TMPDIR=0)); rm -rf $TMPDIR/y", false},
			{"for ((TMPDIR=0; TMPDIR<1; TMPDIR++)); do :; done; rm -rf $TMPDIR/y", false},
			{": ${TMPDIR:=/}; rm -rf $TMPDIR/y", false},
			{"[[ -n ${TMPDIR=/} ]]; rm -rf $TMPDIR/y", false},
			{"cat <<<${TMPDIR:=/}; rm -rf $TMPDIR/y", false},
			{"n=TMPDIR; : ${!n:=/}; ls", false},
		},
		"code that may not run, or runs in a subshell": {
			{"false && TMPDIR=" + s + "; rm -rf $TMPDIR/y", false},
			{"D=/etc; false && D=" + s + " || rm -rf $D/y", false},
			{"D=/etc; true || D=" + s + " && rm -rf $D/y", false},
			{"D=" + s + " && rm -rf $D/y || true", true},
			{"cd /x/.wt/t1/cli && rm -rf build || true", true},
			{"D=/etc; D=" + s + " & rm -rf $D/y", false},
			{"D=" + s + "; echo /etc | read D; rm -rf $D/y", false},
			{"D=" + s + "; (export D); bash -c 'rm -rf $D/y'", false},
			{"D=" + s + "; false && export D; bash -c 'rm -rf $D/y'", false},
		},
		"loops": {
			{"for TMPDIR in /; do :; done; rm -rf $TMPDIR/y", false},
			{"REPLY=" + s + "; select f in a; do rm -rf $REPLY/y; done", false},
			{"D=" + s + "; for i in 1 2; do rm -rf $D/y; done", true},
			{"D=" + s + "; for i in 1 2; do rm -rf $D/y; D=/etc; done", false},
			{"D=" + s + "; while x; do rm -rf $D/y; D=$(x); done", false},
			{"A=" + s + "; B=$A; C=$A; while x; do rm -rf $C/y; C=$B; B=$A; A=/etc; done", false},
			{"D=" + s + "; while rm -rf $D/y; D=/etc; do :; done", false},
			{"for i in 1 2; do bash -c 'rm -rf $TMPDIR/y'; export -n TMPDIR; done", false},
			{strings.Repeat("while a; do ", 9) + ":" + strings.Repeat("; done", 9), false},
		},
		"the environment of a new shell": {
			{"TMPDIR=" + s + "; bash -c 'rm -rf $TMPDIR/y'", true},
			{"TMPDIR=/; bash -c 'rm -rf $TMPDIR/y'", false},
			{"HOME=" + s + "; export -n HOME; bash -c 'rm -rf $HOME/y'", false},
			{"unset TMPDIR; TMPDIR=" + s + "; bash -c 'rm -rf $TMPDIR/y'", false},
			{"D=" + s + "; declare +x D; bash -c 'rm -rf $D/y'", false},
			{"TMPDIR=/ D=$TMPDIR bash -c 'rm -rf $D/y'", false},
			{"env TMPDIR=/ bash -c 'rm -rf $TMPDIR/y'", false},
			{"env -u TMPDIR bash -c 'rm -rf $TMPDIR/y'", false},
			{"env -i bash -c 'rm -rf $TMPDIR/y'", false},
			{"env - rm -rf /etc", false},
			{"env TMPDIR=" + s + " bash -c 'rm -rf $TMPDIR/y'", true},
			{"PWD=/etc bash -c 'rm -rf $PWD/y'", true}, // the new shell sets PWD
		},
		"home and folder": {
			{"HOME=/; rm -rf ~/y", false},
			{"HOME=$(x); rm -rf ~/y", false},
			{"HOME=$(x); cd ~; rm -rf y", false},
			{"HOME=$(x); cd; rm -rf y", false},
			{"HOME=/etc; cd; rm -rf y", false},
			{"HOME=/etc cd; rm -rf y", false},
			{"D=; cd $D; rm -rf y", false},
			{"CDPATH=/; cd etc; rm -rf y", false},
			{"cd ~root; rm -rf y", false},
			{"pushd -n " + s + "; rm -rf y", false},
			{"pushd /etc; pushd " + s + "; pushd; rm -rf y", false},
			{"PWD=" + s + "; cd /etc; rm -rf $PWD/y", false},
			{"PWD=" + s + "; popd; rm -rf $PWD/y", false},
			{"OLDPWD=" + s + "; cd /etc; rm -rf $OLDPWD/y", false},
			{"env -C /etc rm -rf y", false},
			{"cd sub && rm -rf $PWD/y", true},
		},
	}
	for group, rows := range cases {
		t.Run(group, func(t *testing.T) {
			for _, r := range rows {
				a := Analyze(r.in, testEnv)
				if safe := a.Unsure == "" && len(a.Groups) == 0; safe != r.safe {
					t.Errorf("%q: safe %v (unsure %q, groups %v), want %v", r.in, safe, a.Unsure, a.Groups, r.safe)
				}
			}
		})
	}
}

// Each part of an assignment can hold a command.
func TestAnalyzeAssignmentCommands(t *testing.T) {
	for _, in := range []string{"a[1]=$(rm x)", "a[$(rm x)]=1", "a=($(rm x))", "X+=$(rm x)", "X=$(rm x) ls", "export a[1]=$(rm x)", "IFS= read -r a[$(rm x)]"} {
		a := Analyze(in, testEnv)
		if !slices.ContainsFunc(a.Commands, func(c Command) bool { return len(c.Argv) > 0 && c.Argv[0] == "rm" }) {
			t.Errorf("%q: no rm in %+v", in, a)
		}
	}
}

func FuzzAnalyze(f *testing.F) {
	for _, s := range []string{
		"IFS= read -r x", "X= ls", "a[1]=$(rm x)", "a=([1]= 2)", `export "A=1" $B -x`, "declare -a a=()", "((a[0]++))", `let "x=1" y+=2`,
		"for ((;;)); do X=1; done", "while read x; do cd $x; done", "env -i -u A B= bash -c 'echo $B'", "printf -v", "wait -p", "read -a", "exec {x}>f",
		"cd; pushd; popd", "npm run a", "[[ x -eq 1 ]] && ${y:=z} || cat <<<$((q=1)) &",
	} {
		f.Add(s)
	}
	env := testEnv
	env.ReadFile = fakeFiles(map[string]string{"/x/.wt/t1/cli/package.json": `{"scripts":{"a":"A=1 rm $TMPDIR"}}`})
	f.Fuzz(func(t *testing.T, in string) { Analyze(in, env) })
}
