package orders_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

func abs(p string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return p
}

var list = orders.AllowList{
	Runtimes:     []string{"orca"},
	Repos:        []string{abs("/Users/ada/Projects/app"), abs("/Users/ada/work/"), "https://github.com/ada/site"},
	Agents:       []string{"claude", "codex"},
	Environments: []string{"local", "mbp"},
}

func start(repo, agent, env string) orders.WorkOrder {
	return orders.WorkOrder{ID: "o", Runtime: "orca", Payload: session.LaunchRequest{Repo: repo, Agent: agent, Prompt: "go", Environment: env}}
}

func sessionRef(env string) session.SessionRef {
	return session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "orca", ID: env}, ID: "w"}, ID: "t"}
}

func TestStart(t *testing.T) {
	cases := []struct {
		name, repo, agent, env, err string
	}{
		{"exact repo", abs("/Users/ada/Projects/app"), "claude", "", ""},
		{"repo not clean", abs("/Users/ada/Projects/./app/"), "claude", "", ""},
		{"parent folder", abs("/Users/ada/work/api/sub"), "codex", "mbp", ""},
		{"listed URL", "https://github.com/ada/site", "claude", "local", ""},
		{"sibling with prefix", abs("/Users/ada/Projects/app2"), "claude", "", "no repo"},
		{"escape with dots", abs("/Users/ada/work/../secret"), "claude", "", "no repo"},
		{"relative path", "Projects/app", "claude", "", "no repo"},
		{"agent", abs("/Users/ada/Projects/app"), "opencode", "", "agent opencode"},
		{"environment is ignored", abs("/Users/ada/Projects/app"), "claude", "studio", ""},
	}
	for _, c := range cases {
		err := list.Check(start(c.repo, c.agent, c.env))
		if c.err == "" && err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.err)
		}
	}
}

func TestRuntime(t *testing.T) {
	o := start(abs("/Users/ada/Projects/app"), "claude", "")
	o.Runtime = "oversire"
	if err := list.Check(o); err == nil || err.Error() != "The allow list does not have the runtime oversire." {
		t.Fatal(err)
	}
}

func TestOversireRuntime(t *testing.T) {
	l := list
	l.Runtimes = []string{"orca", "oversire"}
	o := start(abs("/Users/ada/Projects/app"), "claude", "")
	o.Runtime = "oversire"
	if err := l.Check(o); err != nil {
		t.Fatal(err)
	}
	o.Payload = session.LaunchRequest{Repo: abs("/Users/ada/elsewhere"), Agent: "claude", Prompt: "go"}
	if err := l.Check(o); err == nil || !strings.Contains(err.Error(), "no repo") {
		t.Fatalf("repo: %v", err)
	}
	o.Payload = session.LaunchRequest{Repo: abs("/Users/ada/Projects/app"), Agent: "gemini", Prompt: "go"}
	if err := l.Check(o); err == nil || !strings.Contains(err.Error(), "agent gemini") {
		t.Fatalf("agent: %v", err)
	}
	s := session.SessionRef{Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "app/APP-2"}, ID: "s-1"}
	for _, p := range []session.Payload{
		session.StopPayload{Session: s},
		session.ReadPayload{Session: s, Lines: 4},
		session.SendPayload{Session: s, Permission: &session.PermissionAnswer{ID: "p-1", Allow: true}},
		session.HistoryPayload{Session: s},
	} {
		if err := l.Check(orders.WorkOrder{Runtime: "oversire", Payload: p}); err != nil {
			t.Errorf("%s: %v", p.Op(), err)
		}
	}
}

func TestSessionOrders(t *testing.T) {
	for _, p := range []session.Payload{
		session.StopPayload{Session: sessionRef("mbp")},
		session.ReadPayload{Session: sessionRef("local"), Lines: 4},
		session.SendPayload{Session: sessionRef("mbp"), Text: "go"},
		session.HistoryPayload{Session: sessionRef("local")},
	} {
		if err := list.Check(orders.WorkOrder{Runtime: "orca", Payload: p}); err != nil {
			t.Errorf("%s: %v", p.Op(), err)
		}
	}
	// The account of a session is not an environment any more.
	if err := list.Check(orders.WorkOrder{Runtime: "orca", Payload: session.HistoryPayload{Session: sessionRef("studio")}}); err != nil {
		t.Errorf("history: %v", err)
	}
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allow.json")
	f := orders.AllowFile{Path: path}
	err := f.Check(start(abs("/Users/ada/Projects/app"), "claude", ""))
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("missing file: %v", err)
	}
	if s := f.Summary(); s.Repos != 0 || s.Runtimes == nil || s.Agents == nil {
		t.Fatalf("summary of missing file: %#v", s)
	}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"runtimes":["orca"],"repos":["/a","/b"],"agents":["claude"],"environments":["local"]}`)
	if err := f.Check(start("/a", "claude", "")); err != nil {
		t.Fatal(err)
	}
	if s := f.Summary(); s.Repos != 2 || s.Agents[0] != "claude" {
		t.Fatalf("summary: %#v", s)
	}
	write(`{`)
	if err := f.Check(start("/a", "claude", "")); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatal(err)
	}
}
