package approve

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/session"
)

const groupCwd = "/x/.wt/t1/cli"

func bash(cmd string) Request {
	in, _ := json.Marshal(map[string]string{"command": cmd})
	return Request{Tool: "Bash", Input: in, Cwd: groupCwd}
}

func edit(tool, field, p string) Request {
	in, _ := json.Marshal(map[string]string{field: p})
	return Request{Tool: tool, Input: in, Cwd: groupCwd}
}

func on() session.ApprovalSettings {
	s := session.DefaultApprovalSettings()
	s.AutoApprove = true
	return s
}

func TestDecideOffGivesNone(t *testing.T) {
	if d := Decide(session.DefaultApprovalSettings(), bash("ls"), Env{}); d.Verdict != "" {
		t.Errorf("got %+v", d)
	}
}

func TestWorktreeBashAllowed(t *testing.T) {
	d := Decide(on(), bash("go test ./..."), Env{})
	if d.Verdict != session.VerdictAllowed || d.Rule != session.RuleWorktreeBash {
		t.Errorf("got %+v", d)
	}
}

func TestOutsideGroupNeedsAllBash(t *testing.T) {
	r := bash("ls")
	r.Cwd = "/Users/u/proj"
	s := on()
	if d := Decide(s, r, Env{}); d.Verdict != "" {
		t.Errorf("no rule: %+v", d)
	}
	s.Rules.AllBash = true
	if d := Decide(s, r, Env{}); d.Rule != session.RuleAllBash || d.Verdict != session.VerdictAllowed {
		t.Errorf("all bash: %+v", d)
	}
}

func TestTestsBuildsEverywhere(t *testing.T) {
	s := on()
	s.Rules.TestsBuilds = true
	r := bash("go test ./...")
	r.Cwd = "/Users/u/proj"
	if d := Decide(s, r, Env{}); d.Rule != session.RuleTestsBuilds {
		t.Errorf("tests: %+v", d)
	}
	r = bash("go test ./... && curl x")
	r.Cwd = "/Users/u/proj"
	if d := Decide(s, r, Env{}); d.Verdict != "" {
		t.Errorf("mixed: %+v", d)
	}
}

func TestHeldByOnGroup(t *testing.T) {
	d := Decide(on(), bash("git push origin main"), Env{})
	if d.Verdict != session.VerdictHeld || d.Group != session.GroupPush || d.Rule != session.RuleWorktreeBash {
		t.Errorf("got %+v", d)
	}
}

func TestGroupOffLetsItPass(t *testing.T) {
	s := on()
	s.AlwaysAsk.Push = false
	r := bash("git push")
	r.Cwd = "/Users/u/proj"
	s.Rules.AllBash = true
	if d := Decide(s, r, Env{}); d.Verdict != session.VerdictAllowed {
		t.Errorf("got %+v", d)
	}
}

func TestUnsureGivesNone(t *testing.T) {
	d := Decide(on(), bash("eval $X"), Env{})
	if d.Verdict != "" || !strings.Contains(d.Reason, "eval") {
		t.Errorf("got %+v", d)
	}
}

func TestEditInsideGroup(t *testing.T) {
	for _, r := range []Request{
		edit("Edit", "file_path", "/x/.wt/t1/cli/a.go"),
		edit("Write", "file_path", "cli/a.go"),
		edit("NotebookEdit", "notebook_path", "/x/.wt/t1/n.ipynb"),
	} {
		if d := Decide(on(), r, Env{}); d.Verdict != session.VerdictAllowed || d.Rule != session.RuleWorktreeEdits {
			t.Errorf("%s: %+v", r.Tool, d)
		}
	}
}

func TestEditOutsideGroupNone(t *testing.T) {
	for _, p := range []string{"/etc/hosts", "/x/.wt/t1/../t2/a", "/x/.wt/t1", "~/a"} {
		if d := Decide(on(), edit("Edit", "file_path", p), Env{}); d.Verdict != "" {
			t.Errorf("%s: %+v", p, d)
		}
	}
	r := edit("Edit", "file_path", "/Users/u/proj/a")
	r.Cwd = "/Users/u/proj"
	if d := Decide(on(), r, Env{}); d.Verdict != "" {
		t.Errorf("no group: %+v", d)
	}
}

func TestEditEnvFileHeld(t *testing.T) {
	d := Decide(on(), edit("Edit", "file_path", "/x/.wt/t1/cloud/.env"), Env{})
	if d.Verdict != session.VerdictHeld || d.Group != session.GroupSecrets {
		t.Errorf("got %+v", d)
	}
}

func TestOtherToolGivesNone(t *testing.T) {
	if d := Decide(on(), Request{Tool: "WebFetch", Cwd: groupCwd}, Env{}); d.Verdict != "" {
		t.Errorf("got %+v", d)
	}
}

func TestWorktreeRoot(t *testing.T) {
	cases := []struct {
		cwd, root string
		ok        bool
	}{
		{"/x/.wt/t1", "/x/.wt/t1", true},
		{"/x/.wt/t1/cli/a", "/x/.wt/t1", true},
		{"/x/.wt/t1/", "/x/.wt/t1", true},
		{"/x/.wtx/t1/cli", "", false},
		{"/x/.wt", "", false},
		{"/x/cli", "", false},
		{"rel/.wt/t1", "", false},
	}
	for _, c := range cases {
		root, ok := WorktreeRoot(c.cwd)
		if root != c.root || ok != c.ok {
			t.Errorf("%s: got %q %v", c.cwd, root, ok)
		}
	}
}

// The command that started the epic is allowed in a group with the defaults.
func TestEpicExampleAllowed(t *testing.T) {
	cmd := "cd /x/.wt/oversire-844/oversire && python3 - <<'EOF'\nprint(1)\nEOF\n" +
		"CONFIG=debug NO_RESTART=1 ./build.sh > /private/tmp/claude-501/s/1/scratchpad/build.log 2>&1; echo rc=$?\n" +
		"D=/private/tmp/claude-501/s/1/scratchpad/epic/shots && rm -f $D/*.png && OverSire.app/Contents/MacOS/oversire --uishots $D a b > /private/tmp/claude-501/s/1/scratchpad/shots.log 2>&1"
	r := bash(cmd)
	r.Cwd = "/x/.wt/oversire-844/oversire"
	if d := Decide(on(), r, Env{}); d.Verdict != session.VerdictAllowed || d.Rule != session.RuleWorktreeBash {
		t.Errorf("got %+v", d)
	}
}

func BenchmarkDecide(b *testing.B) {
	cmd := strings.Repeat("cd /x/.wt/t1/cli && go test ./... 2>&1 | tail -5; echo rc=$?\n", 30)
	r, s := bash(cmd), on()
	for b.Loop() {
		Decide(s, r, Env{})
	}
}

func TestDecideAfterAssignments(t *testing.T) {
	env := Env{Home: "/Users/u", TmpDir: "/var/folders/ab/T"}
	cases := []struct {
		cmd  string
		want session.ApprovalVerdict // empty: no decision
	}{
		{"rm -rf $TMPDIR/y", session.VerdictAllowed},
		{"IFS= read -r x; X= ls; a[1]=2; rm -rf $TMPDIR/y", session.VerdictAllowed},
		{"export TMPDIR=; rm -rf $TMPDIR/y", session.VerdictHeld},
		{"TMPDIR=$(x); rm -rf $TMPDIR/y", ""},
		{"unset TMPDIR; rm -rf $TMPDIR/y", ""},
		{"read TMPDIR; rm -rf $TMPDIR/y", ""},
		{"TMPDIR=$(x) bash -c 'rm -rf $TMPDIR/y'", ""},
	}
	for _, c := range cases {
		if d := Decide(on(), bash(c.cmd), env); d.Verdict != c.want {
			t.Errorf("%q: got %+v, want %q", c.cmd, d, c.want)
		}
	}
}
