package aijobs_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/aijobs"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/wire"
)

const runURL = "https://github.com/o/r/actions/runs/9"

type noRows struct{}

func (noRows) Add(context.Context, wire.EventDraft) {}

type noUsage struct{}

func (noUsage) AddSpend(context.Context, ai.Spend) error { return nil }

// engine is a fake AI service of the key (ai.Engine).
type engine func(p ai.Prompt) (ai.Reply, error)

func (e engine) Run(_ context.Context, p ai.Prompt) (ai.Reply, error) { return e(p) }

func (e engine) key(settings.EngineSettings, string) ai.Engine { return e }

// repo is the CI data of one failed run: the index, the jobs, the logs and the files of the commit.
type repo struct{}

func (repo) Repo(name string) (wire.CIRepoState, error) { return wire.CIRepoState{Repo: name}, nil }

func (repo) RunAnswer(string, string, int) (wire.CIRunAnswer, error) {
	return wire.CIRunAnswer{Run: wire.CIRunView{ID: "9", Attempt: 1, Status: "completed", Conclusion: "failure", URL: runURL}}, nil
}

func (repo) Stored(string, string) (wire.CIRun, bool, error) {
	return wire.CIRun{ID: "9", WorkflowName: "test", Number: 7, HeadBranch: "main", HeadSha: "abcdef123456", DisplayTitle: "Fix the store"}, true, nil
}

func (repo) SourceMachine() string { return "mbp" }

func (repo) Jobs(context.Context, string, string, int) (wire.CIJobsDoc, error) {
	return wire.CIJobsDoc{Jobs: []wire.CIJob{{ID: "1", Name: "lint", Conclusion: "success"}, {ID: "2", Name: "unit", Conclusion: "failure"}}}, nil
}

func (repo) Get(_ context.Context, _, job string, _ int, _ bool) (wire.CILogView, error) {
	return wire.CILogView{Lines: []string{"job " + job, "error: want 3 rows", "exit status 1"}}, nil
}

func (repo) CommitFiles(context.Context, string, string) ([]string, error) {
	return []string{"store.go", "store_test.go"}, nil
}

// TestExplainRun runs `ci explain` of a daemon that owns the automatic work, with a fake AI service.
func TestExplainRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		reply   string
		err     any // the target of the error that the route maps
		text    string
	}{
		{name: "one record", enabled: true,
			reply: "```json\n{\"cause\":\"The store keeps 2 rows.\",\"fix\":\"Keep 3.\",\"confidence\":\"high\"}\n```"},
		{name: "no engine", err: new(ci.NoEngine), text: "Set an AI engine in Settings › AI."},
		{name: "no cause", enabled: true, reply: "I do not know.", err: new(ci.AIFailed), text: "The AI reply had no cause."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var prompts []string
			service := engine(func(p ai.Prompt) (ai.Reply, error) {
				mu.Lock()
				defer mu.Unlock()
				prompts = append(prompts, p.System+"\n"+p.User)
				return ai.Reply{Text: tc.reply}, nil
			})
			dir := t.TempDir()
			book, err := settings.Open(settings.Options{Path: filepath.Join(dir, "settings.json"), Machine: "mbp", Rows: noRows{}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := book.Edit(context.Background(), event.Actor{Type: wire.ActorHuman}, settings.Engine, func(m map[string]any) error {
				m["enabled"], m["baseURL"], m["model"] = tc.enabled, "http://ai.test", "m"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			client := ai.New(ai.Options{Path: filepath.Join(dir, "ai.json"), Settings: book,
				Vault: secret.NewKeychain(nil, "", "oversire.ai", filepath.Join(dir, "secrets"), nil), Key: service.key,
				Usage: noUsage{}, Machine: func() string { return "mbp" }, Now: time.Now})
			if err := client.SetKey(context.Background(), wire.AIKeySet{Key: "test-key-0001"}); err != nil {
				t.Fatal(err)
			}
			oplog, err := fleet.Open(filepath.Join(dir, "store.db"), webserver.RecordShapes(), time.Now)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { oplog.Close() })
			out := ai.NewOutputs(fleet.NewCollection[wire.AIOutput](oplog, "ai-outputs", func() string { return "mbp" }), time.Now)
			cause := owned{aijobs.NewCause(client, out, repo{}, repo{}, repo{})}
			explainer := ci.NewExplainer(repo{}, oplog, nil, cause, ci.NewLimiter(time.Minute, time.Now), nil)
			req := wire.CIExplainRequest{Repo: "o/r"}
			got, err := explainer.Explain(context.Background(), "9", req)
			if tc.err != nil {
				if !errors.As(err, tc.err) || err.Error() != tc.text {
					t.Fatalf("%T %v", err, err)
				}
				return
			}
			if err != nil || got.Cause != "The store keeps 2 rows." || got.Fix != "Keep 3." || got.Confidence != "high" || got.Source != "ai" || got.Job != "2" {
				t.Fatalf("%+v %v", got, err)
			}
			for _, want := range []string{"error: want 3 rows", "job 2", "store.go, store_test.go", "abcdef1", "unit"} {
				if !strings.Contains(prompts[len(prompts)-1], want) {
					t.Fatalf("no %q in %s", want, prompts[len(prompts)-1])
				}
			}
			saved, err := explainer.Explain(context.Background(), "9", req)
			calls := len(prompts) // the Test of the engine and the task
			if err != nil || saved.Source != "cache" || saved.Cause != got.Cause || calls != 2 || !saved.At.Equal(got.At) {
				t.Fatalf("%+v %v, %d calls", saved, err, calls)
			}
			rec, ok, err := oplog.Record("ai-outputs", "ci-explanation:"+runURL+"#1")
			if err != nil || !ok || !strings.Contains(string(rec), `"hash":"`+runURL+`#1"`) {
				t.Fatalf("%s %v %v", rec, ok, err)
			}
		})
	}
}

// owned is the cause job of a daemon that owns the automatic work.
type owned struct{ *aijobs.Cause }

func (owned) Owns() bool { return true }
