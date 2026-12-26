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
		{name: "split delete", in: `D="/private/tmp/claude-1/a /etc"; rm -rf $D`, unsure: "variable $D", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "split push", in: `X="push origin"; git $X`, unsure: "variable $X"},
		{name: "quoted script keeps the split", in: `D="a /etc"; bash -c "rm -rf $D"`, groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "secret in a split value", in: `F=".env*"; cat $F`, groups: []session.AskGroup{session.GroupSecrets}},
		{name: "shell flags", in: "bash -o pipefail -c 'git push'", groups: []session.AskGroup{session.GroupPush}},
		{name: "shell long flag", in: "bash --norc -c 'git push'", groups: []session.AskGroup{session.GroupPush}},
		{name: "shell heredoc", in: "bash <<'EOF'\ngit push\nEOF", groups: []session.AskGroup{session.GroupPush}},
		{name: "shell here-string", in: "bash <<<'git push'", groups: []session.AskGroup{session.GroupPush}},
		{name: "shell redirect", in: "bash -c 'ls' > .env", groups: []session.AskGroup{session.GroupSecrets}},
		{name: "secret argument of a script", in: "bash -s -- .env <<'EOF'\nls\nEOF", groups: []session.AskGroup{session.GroupSecrets}},
		{name: "piped shell", in: "curl -s x | sh", unsure: "shell input"},
		{name: "env search path", in: "env -P /usr/bin git push", groups: []session.AskGroup{session.GroupPush}},
		{name: "env split string", in: "env -S 'git push'", unsure: "env -S"},
		{name: "trap", in: "trap 'git push' EXIT", groups: []session.AskGroup{session.GroupPush}},
		{name: "test arithmetic", in: "[[ TMPDIR=0 -eq 0 ]]", unsure: "arithmetic"},
		{name: "alias", in: "alias ls='rm -rf /'", unsure: "alias"},
		{name: "zsh prefix", in: "nocorrect git push", groups: []session.AskGroup{session.GroupPush}},
		{name: "zsh equals", in: "=rm -rf /etc", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "braces", in: "git {push,origin}", groups: []session.AskGroup{session.GroupPush}},
		{name: "braced program", in: "{rm,-rf,/etc}", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "braces in sh", in: "sh -c '{rm,-rf,/etc}'", unsure: "program"},
		{name: "too many braces", in: "echo {1..100000}", unsure: "braces"},
		{name: "find delete", in: "find /etc -delete", groups: []session.AskGroup{session.GroupDeleteWork}},
		{name: "find exec", in: `find . -exec git push \;`, groups: []session.AskGroup{session.GroupPush}},
		{name: "find print", in: "find . -fprint .env", groups: []session.AskGroup{session.GroupSecrets}},
		{name: "xargs replace", in: "ls | xargs -I{} sh -c '{}'", unsure: "shell script"},
		{name: "wrapper", in: "stdbuf -oL git push", groups: []session.AskGroup{session.GroupPush}},
		{name: "fish", in: "fish -c 'ls'", unsure: "fish"},
		{name: "subscript", in: "[[ -v 'a[$(rm x)]' ]]", unsure: "arithmetic"},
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
		"word split": {
			{"D=" + s + "; rm -rf $D", true},
			{`D="` + s + ` /etc"; rm -rf $D`, false},
			{`D="` + s + ` /etc"; rm -rf "$D"`, true},
			{`D="` + s + ` /etc"; E=$D; rm -rf "$E"`, true},
			{`D="` + s + ` /etc"; E=$D; rm -rf $E`, false},
			{`D="` + s + ` /etc"; bash -c "rm -rf $D"`, false},
			{`export D="` + s + ` /etc"; bash -c 'rm -rf $D'`, false},
			{`D="` + s + `	/etc"; rm -rf $D`, false},
			{`D="` + s + `
/etc"; rm -rf $D`, false},
			{`D=$'` + s + `\n/etc'; rm -rf $D`, false},
			{`X=$'push\torigin'; git $X`, false},
			{`git $'pu\x73h'`, false},
			{`git commit -m $'a\nb'`, true},
			{`X="push origin"; git $X`, false},
			{`X=push\ origin; git $X`, false},
			{`D="` + s + `/*"; rm -rf $D`, false},
			{`D="` + s + `/?"; rm -rf $D`, false},
			{`D="` + s + `/[a]"; rm -rf $D`, false},
			{`M="a b"; git commit -m "$M"`, true},
			{`F="-v -count=1"; go test $F ./x/`, true},
			{`P="./a ./b"; go vet $P`, true},
			{`L="/tmp/a b"; ls $L`, true},
			{`F=".env x"; cat $F`, false},
			{`C="rm -rf /etc"; $C`, false},
			{`C="rm -rf /etc"; timeout 5 $C`, false},
			{`C="rm -rf /etc"; env $C`, false},
			{`C="rm -rf /etc"; nohup $C`, false},
			{`T="5 git push"; timeout $T`, false},
			{`X="1 git push"; env A=$X ls`, false},
			{`A="pr merge"; gh $A 1`, false},
			{`A="pr merge"; gh $A`, false},
			{`A="--json state"; gh pr view 1 $A`, true},
			{`S="run deploy"; npm $S`, false},
			{`F="-c reboot"; bash $F`, false},
			{`V="TMPDIR=/ x"; export $V`, false},
			{`V="a TMPDIR"; read $V; ls`, false},
			{`F="-v TMPDIR /"; printf $F; rm -rf $TMPDIR/y`, false},
			{`F="-n -p TMPDIR"; wait $F; rm -rf $TMPDIR/y`, false},
			{"IFS=,; D=" + s + "; rm -rf $D", false},
			{`IFS=,; D=` + s + `; rm -rf "$D"`, true},
			{"export IFS=/; D=" + s + "; rm -rf $D", false},
			{"read IFS; D=" + s + "; rm -rf $D", false},
			{"for i in 1 2; do rm -rf $TMPDIR/y; IFS=/; done", false},
			{"(IFS=/); rm -rf $TMPDIR/y", true},
			{"IFS= read -r x; rm -rf $TMPDIR/y", true},
			{`while IFS= read -r f; do echo "$f"; done; rm -rf $TMPDIR/y`, true},
		},
		"shell flags and input": {
			{"bash -c 'go test ./...'", true},
			{"bash -lc 'go test ./...'", true},
			{"bash -eo pipefail -c 'go test ./...'", true},
			{"bash -o pipefail -c 'rm -rf /etc'", false},
			{"bash -oe pipefail -c 'rm -rf /etc'", false},
			{"bash +o posix -O extglob -c 'rm -rf /etc'", false},
			{"bash --norc -c 'rm -rf /etc'", false},
			{"bash --rcfile f -c 'rm -rf /etc'", false},
			{"bash -c -x 'rm -rf /etc'", false},
			{"bash -c -- 'rm -rf /etc'", false},
			{"zsh -f -o errexit -c 'git push'", false},
			{"zsh -oerrexit -c 'git push'", false},
			{"cat f | zsh -onotify", false},
			{"bash -oo pipefail errexit -c 'git push'", false},
			{"bash -c", false},
			{"bash --version", true},
			{"bash build.sh", true},
			{"sh -x ./s.sh -c", true},
			{"cat s.sh | bash -n", true},
			{"ls *.sh | xargs -n1 bash -n", true},
			{"cat f | grep x", true},
			{"cat f | sh", false},
			{"cat f | bash -s", false},
			{"cat f | bash -s -- a", false},
			{"cat f | bash -", false},
			{"cat f | bash /dev/stdin", false},
			{"cat f | sudo sh", false},
			{"cat f | env bash", false},
			{"cat f | xargs bash", false},
			{"cat f | xargs sh -c", false},
			{"ls | xargs -n1 sh -c 'echo $0'", true},
			{"sh < s.sh", false},
			{"bash", false},
			{"bash <<'EOF'\ngo test ./...\nEOF", true},
			{"bash <<\\EOF\ngo test ./...\nEOF", true},
			{"bash -s <<-\"EOF\"\n\tgo test ./...\n\tEOF", true},
			{"bash <<'EOF'\nrm -rf /etc\nEOF", false},
			{"bash <<-'EOF'\n\trm -rf /etc\n\tEOF", false},
			{"bash <<'EOF'\necho a \\\n; rm -rf /etc\nEOF", false},
			{"bash <<EOF\nls\nEOF", false},
			{"bash <<<'ls'", true},
			{`bash <<<"$X"`, false},
			{"bash <<'EOF' < s.sh\nls\nEOF", false},
			{"cat f | bash <<'EOF'\nls\nEOF", false},
			{"bash build.sh <<'EOF'\ny\nEOF", true},
			{"python3 - <<'EOF'\nprint(1)\nEOF", true},
		},
		"env, wrappers and trap": {
			{"timeout ${T}s go test ./...", true},
			{"env -P /usr/bin ls", true},
			{"env -P /usr/bin rm -rf /etc", false},
			{"env -iP /usr/bin git push", false},
			{"env -S 'ls'", false},
			{"env -iS 'ls'", false},
			{"env --split-string=ls", false},
			{"env -uSHELL ls", true},
			{"env -iu FOO git push", false},
			{"env -iC /etc rm -rf y", false},
			{"ls | xargs -0n 1 rm", false},
			{"sudo -Eu root ls", false},
			{"trap - EXIT; trap '' INT; trap -p", true},
			{`timeout 60 "$(go env GOPATH)/bin/golangci-lint" run`, true},
			{`timeout 60 "$(which rm)" -rf /etc`, false},
			{`A="a b"; timeout 5 $A/tool`, false},
			{"trap 'echo done' EXIT", true},
			{"sleep 1 & p=$!; trap 'kill $p' EXIT", true},
			{"trap 'rm -rf " + s + "/y' EXIT", true},
			{`D=` + s + `; trap "rm -rf $D/y" EXIT`, true},
			{"trap 'rm -rf /etc' EXIT", false},
			{"builtin trap -- 'git push' INT TERM", false},
			{"D=" + s + "; trap 'rm -rf $D' EXIT; D=/etc", false},
			{"trap 'rm -rf $TMPDIR/y' EXIT; TMPDIR=/", false},
			{"trap 'rm -rf build' EXIT; cd /", false},
			{`trap "$x" EXIT`, false},
		},
		"number tests": {
			{"[[ $# -eq 0 ]]", true},
			{"[[ $? -ne 0 ]] && echo x", true},
			{"[[ ${#a[@]} -gt -1 ]]", true},
			{"[[ $n -lt 10 ]]", true},
			{"[[ n -le 0x1f ]]", true},
			{`[[ "$(wc -l < f)" -ge 1 ]]`, true},
			{`n=" 5"; [[ $n -eq 5 ]]`, true},
			{"[[ $((n+1)) -eq 2 ]]", true},
			{"[[ a == TMPDIR=0 ]]; rm -rf $TMPDIR/y", true},
			{"[ TMPDIR=0 -eq 0 ]", true},
			{"[[ TMPDIR=0 -eq 0 ]]; rm -rf $TMPDIR/y", false},
			{"[[ 0 -ne TMPDIR=0 ]]", false},
			{`[[ -n x && ( "TMPDIR=0" -lt 1 ) ]]`, false},
			{"[[ a[0] -le 1 ]]", false},
			{"[[ TMPDIR++ -ge 1 ]]", false},
			{"x='TMPDIR=0'; [[ x -eq 0 ]]", false},
			{"x='TMPDIR=0'; y=x; [[ $y -gt 0 ]]", false},
			{`[[ "TMPDIR=$z" -eq 0 ]]`, false},
			{`x="TMPDIR=$(y)"; [[ $x -eq 0 ]]`, false},
		},
		"a redirect that fails": {
			{"D=" + s + "; rm -rf $D >/dev/null 2>&1", true},
			{"D=" + s + " >/no/file; rm -rf $D/y", false},
			{"D=/etc; D=" + s + " 2>/dev/null; rm -rf $D/y", false},
			{"D=/etc; export D=" + s + " >/no/file; rm -rf $D/y", false},
		},
		"prefix of a special builtin": {
			{"D=" + s + "; X=/etc ls; rm -rf $D", true},
			{"D=" + s + "; D=/etc echo; rm -rf $D", true},
			{"D=" + s + "; D=/etc command :; rm -rf $D", true},
			{"D=" + s + "; D=/etc :; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc exec; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc exit; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc return; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc set; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc shift; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc times; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc trap; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc unset x; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc break; rm -rf $D/y", false},
			{"D=" + s + "; D=/etc continue; rm -rf $D/y", false},
		},
		"alias": {
			{"alias ls='rm -rf /'", false},
			{"builtin alias x=y", false},
		},
		"zsh prefixes": {
			{"noglob rm -rf /etc", false},
			{"nocorrect git push", false},
			{"- git push", false},
			{"=rm -rf /etc", false},
			{"=git push", false},
			{"repeat 2 git push", false},
			{"noglob ls", true},
			{"noglob rm -rf $TMPDIR/y", true},
			{"X=1 noglob git status", true},
		},
		"braces": {
			{"git {push,origin}", false},
			{"{rm,-rf,/etc}", false},
			{"rm -rf {/etc,/private/tmp/claude-1/a}", false},
			{"rm -rf /x/.wt/t1/cli/{a,../../..}", false},
			{"rm -rf ~{root,x}", false},
			{"ax=/etc; a=" + s + "; rm -rf $a{x,y}", false},
			{"ax=/etc; a=" + s + "; rm -rf $a{x/y,z}", false},
			{"echo $HOME{,}; echo ${HOME}{a,b}", true},
			{"rm /x/.wt/t1/cli/{a,b} =ls", false},
			{"cat .env{,.local}", false},
			{"ls > {.env,x}", false},
			{"export D={/private/tmp/claude-1/a,/etc}; rm -rf $D", false},
			{"echo {1..100000}", false},
			{"echo {a,b}{c,d}{e,f}{g,h}{i,j}{k,l}{m,n}{o,p}{q,r}", false},
			{"ls {a,b}", true},
			{"mkdir -p x/{a,b}", true},
			{"rm -rf /x/.wt/t1/cli/{a,b}", true},
			{"git add src/{a,b}.go", true},
			{"git log @{u}.. HEAD@{1}", true},
			{"D={a,b}; echo $D {1..3}", true},
			{"sh -c '{rm,-rf,/etc}'", false},
			{"sh -c 'git {push,origin}'", false},
			{"dash -c 'git -C {a,b} push'", false},
			{"sh -c 'cat .env{,}'", false},
			{"sh -c 'mkdir -p x/{a,b}'", true},
			{`sh -c 'bash -c "rm -rf x/{a,b}"'`, true},
		},
		"find": {
			{"find . -name '*.go' | head", true},
			{"find . -type f -exec grep -l x {} +", true},
			{"find . -name '*.go' -exec wc -l {} +", true},
			{"find . -name '*.orig' -delete", true},
			{"find -delete", true},
			{"find /private/tmp/claude-1/a -delete", true},
			{"find /etc -delete", false},
			{"find /etc /private/tmp/claude-1/a -delete", false},
			{"find -L /etc -name x -delete", false},
			{"find -f /etc -delete", false},
			{`find "$D" -delete`, false},
			{"cd /; find -delete", false},
			{`find . -exec rm {} \;`, false},
			{"find /etc -exec rm -rf {} +", false},
			{`find . -exec rm -rf /etc \;`, false},
			{`find . -exec git push \;`, false},
			{`find . -ok git push \;`, false},
			{`find . -execdir rm -rf x \;`, false},
			{`find . -okdir rm -rf x \;`, false},
			{`find . -exec sh -c '{}' \;`, false},
			{`find . -exec {} \;`, false},
			{`find . -exec git $x \;`, false},
			{`find . -exec sh -c 'grep x "$1"' _ {} \;`, true},
			{`find . -exec cd /etc \; ; rm -rf y`, true},
			{"find . -fprint .env", false},
			{"find -files0-from list -delete", false},
			{"find . -fprintf .env x", false},
			{"find . -fls /private/tmp/claude-1/a/o", true},
			{`D="-name x -delete"; find . $D`, false},
		},
		"xargs replace text": {
			{"ls | xargs -I{} echo {}", true},
			{"ls | xargs -I{} grep x {}", true},
			{"ls | xargs -0I{} mv {} d/", true},
			{"ls | xargs -I{} sh -c '{}'", false},
			{"ls | xargs -I{} {}", false},
			{"ls | xargs -I {} sh -c 'echo {}'", false},
			{"ls | xargs -J % % -rf", false},
			{"ls | xargs -I@ git @", false},
			{"ls | xargs -I aI echo x", true},
			{"ls | xargs -i {}", false},
			{"ls | xargs --replace=X X", false},
			{`ls | xargs -I "$r" echo`, false},
			{"ls | xargs -eI git push", false},
			{"ls | xargs -lI git push", false},
			{"ls | xargs --max-args 1 git push", false},
		},
		"more wrappers and flags": {
			{"stdbuf -oL go test ./...", true},
			{"stdbuf -oL git push", false},
			{"stdbuf -o L git push", false},
			{"stdbuf --output L git push", false},
			{"caffeinate -dimsu go test ./...", true},
			{"caffeinate -i git push", false},
			{"caffeinate -t 60 git push", false},
			{"env --unset FOO ls", true},
			{"env --unset FOO git push", false},
			{"env --argv0 x git push", false},
			{"env --chdir /etc rm -rf y", false},
			{"gtimeout 5 git push", false},
			{"command git push -v", false},
			{"command rm -v -rf /etc", false},
			{"command -v git push", true},
			{"cd sub /etc; rm -rf y", false},
			{"timeout --signal KILL 5 git push", false},
			{"timeout --kill-after 5 5 git push", false},
			{"nice --adjustment 5 git push", false},
			{"sudo --user root ls", false},
			{"nohup -- git push", false},
			{"zsh --emulate sh -c 'git push'", false},
			{"git --config-env a.b=HOME push", false},
			{"git --attr-source HEAD push", false},
			{"npm -C../x run build", false},
			{"wait -n -pTMPDIR; rm -rf $TMPDIR/y", false},
			{"fish -c 'git push'", false},
			{"fish --command 'ls'", false},
			{"echo x | fish", false},
			{"fish x.fish", true},
			{"fish --version", true},
		},
		"arithmetic": {
			{"x='TMPDIR=0'; ((x))", false},
			{"x='TMPDIR=0'; echo $((x + 1))", false},
			{"x='TMPDIR=0'; let x", false},
			{"x='TMPDIR=0'; echo ${a[x]}", false},
			{"x='TMPDIR=0'; echo ${a:x}", false},
			{"x='TMPDIR=0'; a[x]=1", false},
			{"x='TMPDIR=0'; for ((;x;)); do :; done", false},
			{"[[ -v 'a[$(rm x)]' ]]", false},
			{"test -v 'a[$(rm x)]'", false},
			{"[ -v 'a[$(rm x)]' ]", false},
			{"read 'a[$(rm x)]'", false},
			{"printf -v 'a[$(rm x)]' y", false},
			{"y='a[$(rm x)]'; echo ${!y}", false},
			{"y=HOME; echo ${!y} ${!a[@]}", true},
			{"unset 'a[$(rm x)]'", false},
			{"i=0; while ((i<3)); do ((i++)); done", true},
			{"n=$(wc -l < f); echo $((n+1)) $((10#$m))", true},
			{"a=(1 2); echo ${a[@]} ${a[0]} ${a[-1]} ${#a[@]} ${x:0:7}", true},
			{"[[ -v HOME ]] && [[ -v a[0] ]] && [ -n x ]", true},
			{`read -p "Overwrite [y/N] " a`, true},
			{"x=2.5; y=1e3; echo $((x * y))", true},
		},
		"a cd with a redirect": {
			{"cd /etc; cd /x/.wt/t1/cli >/no/file; rm -rf y", false},
			{"{ cd sub; } >log; rm -rf build", false},
			{"cd sub >log && rm -rf build", false},
			{"cd /x/.wt/t1/cli 2>/dev/null && rm -rf build", true},
			{"cd sub >/dev/null 2>&1; rm -rf build", true},
			{"pushd sub >/dev/null; rm -rf build", true},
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
