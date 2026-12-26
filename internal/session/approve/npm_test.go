package approve

import (
	"errors"
	"testing"

	"github.com/oversire/cli/internal/session"
)

func fakeFiles(files map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("missing")
	}
}

func npmEnv(files map[string]string) Env {
	return Env{Cwd: "/x/.wt/t1/web", Root: "/x/.wt/t1", ReadFile: fakeFiles(files)}
}

func TestNpmRunDeployScript(t *testing.T) {
	env := npmEnv(map[string]string{"/x/.wt/t1/web/package.json": `{"scripts":{"deploy":"wrangler deploy"}}`})
	a := Analyze("npm run deploy", env)
	if len(a.Groups) != 1 || a.Groups[0] != session.GroupDeploy || a.Unsure != "" {
		t.Fatalf("got %+v", a)
	}
	var from string
	for _, c := range a.Commands {
		from = c.From
	}
	if from != "npm run deploy" {
		t.Errorf("from %q", from)
	}
}

func TestNpmRunReleaseScriptPushes(t *testing.T) {
	env := npmEnv(map[string]string{"/x/.wt/t1/web/package.json": `{"scripts":{"release":"npm test && git push --tags"}}`})
	a := Analyze("pnpm run release", env)
	if len(a.Groups) != 1 || a.Groups[0] != session.GroupPush {
		t.Fatalf("got %+v", a)
	}
}

func TestNpmRunUnknownScript(t *testing.T) {
	env := npmEnv(map[string]string{"/x/.wt/t1/web/package.json": `{"scripts":{"build":"tsc"}}`})
	if a := Analyze("npm run lint", env); a.Unsure != "" || len(a.Groups) != 0 {
		t.Errorf("lint: %+v", a)
	}
	a := Analyze("npm run deploy:prod", env)
	if a.Unsure == "" || len(a.Groups) != 1 {
		t.Errorf("deploy:prod: %+v", a)
	}
	if a := Analyze("npm --prefix ../x run build", env); a.Unsure == "" {
		t.Error("prefix is sure")
	}
}

func TestNpmScriptRunsPrePost(t *testing.T) {
	env := npmEnv(map[string]string{"/x/.wt/t1/web/package.json": `{"scripts":{"build":"tsc","postbuild":"git push"}}`})
	if a := Analyze("npm run build", env); len(a.Groups) != 1 {
		t.Errorf("got %+v", a)
	}
}

func TestPackageJSONSearchStopsAtRoot(t *testing.T) {
	files := map[string]string{"/x/.wt/package.json": `{"scripts":{"deploy":"x"}}`, "/x/.wt/t1/package.json": `{"scripts":{}}`}
	if _, _, ok := scriptText("/x/.wt/t1/web/src", "deploy", fakeFiles(files), "/x/.wt/t1"); ok {
		t.Error("found a script above the root")
	}
	files["/x/.wt/t1/package.json"] = `{"scripts":{"deploy":"y"}}`
	text, dir, ok := scriptText("/x/.wt/t1/web/src", "deploy", fakeFiles(files), "/x/.wt/t1")
	if !ok || text != "y" || dir != "/x/.wt/t1" {
		t.Errorf("got %q %q %v", text, dir, ok)
	}
	if _, _, ok := scriptText("/elsewhere", "deploy", fakeFiles(files), "/x/.wt/t1"); ok {
		t.Error("found a script outside the root")
	}
}

// A script gets the variables of the line, and it can set its own.
func TestNpmScriptVariables(t *testing.T) {
	env := npmEnv(map[string]string{"/x/.wt/t1/web/package.json": `{"scripts":{"clean":"D=dist && rm -rf $D $TMPDIR/y"}}`})
	env.TmpDir = "/var/folders/ab/T"
	for in, safe := range map[string]bool{"npm run clean": true, "TMPDIR=/ npm run clean": false, "export TMPDIR=; npm run clean": false} {
		a := Analyze(in, env)
		if got := a.Unsure == "" && len(a.Groups) == 0; got != safe {
			t.Errorf("%q: safe %v (%+v), want %v", in, got, a, safe)
		}
	}
}
