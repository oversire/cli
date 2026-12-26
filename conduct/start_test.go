package conduct

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/oversire/cli/action"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

// fakeScopes is the answer of epic.scope for each epic or key, with all its relations loaded unless it says.
var fakeScopes = map[string]string{
	"4a44bd": `{"kind":"epic","project":"OVERSIRE","shortId":"4a44bd","item":"EPIC-7C21B1F0C2D4","title":"Run scope","relations":{"loaded":3,"total":3},
		"leaves":[{"key":"OVERSIRE-1","title":"One","blockers":[],"external":[]},
		{"key":"OVERSIRE-3","title":"Three","parent":"OVERSIRE-2","blockers":[],"external":["OVERSIRE-7"]}]}`,
	"OVERSIRE-2": `{"kind":"parent","project":"OVERSIRE","key":"OVERSIRE-2","item":"OVERSIRE-2","title":"Parent","relations":{"loaded":1,"total":1},
		"leaves":[{"key":"OVERSIRE-3","title":"Three","parent":"OVERSIRE-2","blockers":[],"external":[]}]}`,
	"ffffff": `{"kind":"epic","project":"OVERSIRE","shortId":"ffffff","relations":{"loaded":2,"total":5},"leaves":[]}`,
}

var fakeSpecs = map[string]string{
	"OVERSIRE-1": "## Technical plan\n### Changes\n##### cli/cmd/x.go\n#### oversire/Sources/A.swift\n",
	"OVERSIRE-3": "### Changes\n#### cloud/src/index.ts\n",
}

// fakePeers is a group of mbp and mini. It keeps the call that it got.
type fakePeers struct {
	path string
	body wire.ConductStart
}

func (*fakePeers) Members() []wire.GroupMember {
	return []wire.GroupMember{{Machine: "mbp"}, {Machine: "mini"}}
}

func (p *fakePeers) Call(_ context.Context, machine, method, path string, body, out any) error {
	p.path, p.body = machine+" "+method+" "+path, body.(wire.ConductStart)
	*out.(*wire.ConductLaunched) = wire.ConductLaunched{Scope: p.body.Scope, Machine: machine, Key: "conduct:r-4a44bd"}
	return nil
}

func TestStartActions(t *testing.T) {
	ws := t.TempDir()
	for _, dir := range []string{"cli/.git", "cloud/.git", "oversire/.git", "docs"} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", ws)
	type rig struct {
		sessions *fakeSessions
		peers    *fakePeers
	}
	preview := func(t *testing.T, a action.Answer) wire.ConductPreview {
		t.Helper()
		p, ok := a.Data.(wire.ConductPreview)
		if !ok {
			t.Fatalf("%+v", a)
		}
		return p
	}
	for _, tc := range []struct {
		name, id, args string
		root           string // of the project; empty: the workspace
		runs           []wire.ConductRun
		refused        string // the text of a call that did not run
		check          func(t *testing.T, r rig, a action.Answer)
	}{
		{name: "plan of an epic", id: "conduct.preview", args: `{"epic":"4a44bd"}`, check: func(t *testing.T, r rig, a action.Answer) {
			p := preview(t, a)
			run := p.Run
			if len(p.Problems) != 0 || run.Machine != "mbp" || run.Root != ws || run.Slots != 4 || run.Workers != wire.ConductSubagent ||
				!reflect.DeepEqual(run.Repos, []string{"cli", "cloud", "oversire"}) || a.Summary != strings.Join(p.Lines, "\n") || r.sessions.launch != nil {
				t.Fatalf("%+v", p)
			}
			one, three := run.Tickets[0], run.Tickets[1]
			if !reflect.DeepEqual(one.Repos, []string{"cli", "oversire"}) || !reflect.DeepEqual(three.Repos, []string{"cloud"}) || three.Parent != "OVERSIRE-2" ||
				!reflect.DeepEqual(three.External, []string{"OVERSIRE-7"}) || len(one.External) != 0 {
				t.Fatalf("%+v", run.Tickets)
			}
		}},
		{name: "choices of a parent", id: "conduct.preview", args: `{"key":"OVERSIRE-2","repos":["cli"],"slots":2,"workers":"session","agent":"codex-general",
			"gateMerge":"off","finish":"stop","finishCheck":["cli:go test"],"workerMachines":["mini"]}`, check: func(t *testing.T, r rig, a action.Answer) {
			p := preview(t, a)
			run := p.Run
			if len(p.Problems) != 0 || run.Scope.Key != "OVERSIRE-2" || run.Slots != 2 || run.Agent != "codex-general" || p.Account != "codex:glm" ||
				run.Gates.Merge != wire.MergeGateOff || run.Gates.Finish != wire.FinishStop || !reflect.DeepEqual(run.Gates.Extra, []string{"cli:go test"}) ||
				!reflect.DeepEqual(run.Repos, []string{"cli"}) || !reflect.DeepEqual(run.WorkerMachines, []string{"mini"}) || !reflect.DeepEqual(p.Agents, []string{"codex-general"}) {
				t.Fatalf("%+v", p)
			}
		}},
		{name: "problems of the choices", id: "conduct.preview", args: `{"epic":"4a44bd","workers":"session","repos":["web"],"workerMachines":["top"]}`,
			check: func(t *testing.T, _ rig, a action.Answer) {
				p := preview(t, a)
				want := []string{"Give the agent of the session workers.", "The workspace has no repo web.", "top is not a machine of the group. The group has mbp, mini."}
				if !reflect.DeepEqual(p.Problems, want) || !strings.HasSuffix(a.Summary, "problem  "+want[2]) {
					t.Fatalf("%v\n%s", p.Problems, a.Summary)
				}
			}},
		{name: "root on another machine", id: "conduct.preview", args: `{"epic":"4a44bd","machine":"mini"}`, root: "~/none", check: func(t *testing.T, _ rig, a action.Answer) {
			// The repos are the linked repos of the project, and the other machine expands the root.
			if run := preview(t, a).Run; run.Root != "~/none" || !reflect.DeepEqual(run.Repos, []string{"cli"}) {
				t.Fatalf("%+v", run)
			}
		}},
		{name: "relations not loaded", id: "conduct.start", args: `{"epic":"ffffff"}`, refused: "Relations 2 of 5 loaded: try again."},
		{name: "no root", id: "conduct.preview", args: `{"epic":"4a44bd"}`, root: "none", refused: "The project OVERSIRE has no workspace root. Set it in Settings › Projects."},
		{name: "no scope", id: "conduct.preview", args: `{}`, refused: "Give an epic or the key of a parent item."},
		{name: "open run", id: "conduct.start", args: `{"epic":"4a44bd"}`, runs: []wire.ConductRun{run("r-4a44bd", wire.ConductRunning, t0)},
			refused: "The run r-4a44bd is open for this scope."},
		{name: "plan with a problem", id: "conduct.start", args: `{"epic":"4a44bd","slots":9}`, refused: "slots must be 1 to 8."},
		{name: "launch here", id: "conduct.start", args: `{"key":"OVERSIRE-2","conductor":"opencode:glm-5.4"}`, check: func(t *testing.T, r rig, a action.Answer) {
			l := r.sessions.launch
			if a.Summary != "The conductor starts on mbp as conduct:r-oversire-2." || l == nil || l.Repo != ws || l.Agent != "opencode" || l.Model != "glm-5.4" ||
				!strings.Contains(l.Prompt, "`oversire conduct start OVERSIRE-2`") || r.peers.path != "" {
				t.Fatalf("%q %+v", a.Summary, l)
			}
		}},
		{name: "launch on a member", id: "conduct.start", args: `{"epic":"4a44bd","machine":"mini"}`, root: "~/", check: func(t *testing.T, r rig, a action.Answer) {
			s := r.peers.body
			if r.peers.path != "mini POST /v1/runs" || !s.Launch || s.DryRun || s.Machine != "mini" || s.Root != "~/" || len(s.Tickets) != 2 ||
				a.Summary != "The conductor starts on mini as conduct:r-4a44bd." || r.sessions.launch != nil {
				t.Fatalf("%q %+v", a.Summary, s)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := rig{&fakeSessions{rt: "orca"}, &fakePeers{}}
			book := action.NewBook(action.Options{Machine: "mbp"})
			book.Add(action.Spec{ID: "epic.scope", Title: "Run scope", Help: "The scope.", Kind: action.Read, Command: "epic scope",
				Run: func(_ context.Context, c action.Call) (action.Answer, error) {
					var in struct{ Epic, Key string }
					if err := c.Decode(&in); err != nil || in.Epic+in.Key == "" {
						return action.Answer{}, action.NotAllowed("Give an epic or the key of a parent item.")
					}
					return action.Answer{Data: json.RawMessage(fakeScopes[in.Epic+in.Key])}, nil
				}})
			routes := NewRoutes(homeEngine(t, tc.runs...), webserver.NewForward(homeIs{}, nil), "mbp", nil).WithLaunch(r.sessions, r.sessions, homeIs{}).
				WithAgents(func() ([]wire.AgentView, error) {
					return []wire.AgentView{{Def: wire.AgentDef{Name: "codex-general", Account: "codex:glm"}}}, nil
				})
			book.Add(routes.Actions(StartDeps{Book: book, Peers: r.peers,
				Spec:    func(key string) (string, error) { return fakeSpecs[key], nil },
				Machine: func() string { return "mbp" },
				Project: func(string) (string, []string) {
					root := ws
					if tc.root != "" {
						root = strings.TrimPrefix(tc.root, "none")
					}
					return root, []string{"oversire/cli", "oversire"}
				}})...)
			a, err := book.Run(context.Background(), tc.id, action.Call{Args: json.RawMessage(tc.args)})
			if tc.refused != "" {
				if !action.Refused(err) || err.Error() != tc.refused || r.sessions.launch != nil || r.peers.path != "" {
					t.Fatalf("%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, r, a)
		})
	}
}
