package main

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/ai"
	coreapp "github.com/oversire/cli/internal/core/app"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
)

func TestAICommand(t *testing.T) {
	for _, tc := range []struct {
		name  string
		args  []string
		stdin string
		agent bool
		data  string // the answer of the action

		code  int    // the exit code of an error; 0 is ok
		call  string // the action and its args
		key   string // the body of the key route
		print []string
	}{
		{name: "status", args: []string{"status"},
			data: `{"enabled":true,"ready":true,"engine":"api-key","keyPrint":"1a2b","today":{"calls":3,"automatic":2,"limit":300,"input":9,"output":4},
				"engines":[{"id":"api-key","label":"API key","ready":false,"why":"No API key is set."}]}`,
			call: "ai.status {}", print: []string{"api-key", "waits: No API key is set.", "3, 2 automatic of 300", "9 in, 4 out"}},
		{name: "clis", args: []string{"clis", "--refresh"},
			data: `[{"harness":"claude","version":"2.1.0","ready":true,"login":"subscription","jobs":true},{"harness":"codex","jobs":false,"detail":"codex cannot run."}]`,
			call: `ai.clis {"refresh":true}`, print: []string{"HARNESS", "claude", "subscription", "codex cannot run."}},
		{name: "test", args: []string{"test", "--engine", "local-cli"}, data: `{"ms":12}`, call: `ai.test {"engine":"local-cli"}`},
		{name: "key set", args: []string{"key", "set"}, stdin: "sk-test-123\n", key: `{"key":"sk-test-123"}`, print: []string{"has the AI key"}},
		{name: "key rm", args: []string{"key", "rm"}, key: `{"key":""}`, print: []string{"deleted the AI key"}},
		{name: "key in the command line", args: []string{"key", "set", "sk-test-123"}, code: 2},
		{name: "agent sets the key", args: []string{"key", "set"}, stdin: "sk-test-123\n", agent: true, code: 1},
		{name: "agent deletes the key", args: []string{"key", "rm"}, agent: true, code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, tc.stdin)
			if tc.agent {
				agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"})
			}
			var keys []string
			app := appDaemon(t, c, webserver.Route{Pattern: "PUT /v1/ai/key", Access: webserver.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				keys = append(keys, string(b))
				w.WriteHeader(http.StatusNoContent)
			}})
			answerWith(app, coreapp.AppCallOK, "ok.", tc.data)
			err := c.dispatch(context.Background(), append([]string{"ai"}, tc.args...))
			if tc.code == 0 && err != nil || tc.code != 0 && exitCode(err) != tc.code {
				t.Fatal(err)
			}
			if want := slices.DeleteFunc([]string{tc.key}, func(s string) bool { return s == "" }); !slices.Equal(keys, want) {
				t.Fatal(keys)
			}
			if tc.call != "" {
				if call := app.last(t); call.Action+" "+string(call.Args) != tc.call {
					t.Fatal(call.Action, string(call.Args))
				}
			} else if app.count() != 0 {
				t.Fatal("the CLI called the app")
			}
			for _, want := range tc.print {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("no %q in %q", want, out)
				}
			}
			if strings.Contains(out.String(), "sk-test-123") {
				t.Fatal("the key is in the output")
			}
		})
	}
}

// The cost of a call with the AI key makes one usage row for each reply.
func TestAISpendRow(t *testing.T) {
	rows := usagetest.Open(t, time.Now)
	spend := aiSpend{rows: rows, machine: func() string { return "mbp" }}
	in := ai.Spend{ID: "api-key:r9", Harness: "api-key", Session: "ai-jobs", Model: "m-1", Item: "ACME-1", At: time.Now(),
		Input: 6, Output: 3, CacheRead: 4}
	for range 2 {
		if err := spend.AddSpend(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	page, err := rows.Usage().UsageTail(context.Background(), 0, 10)
	if err != nil || len(page.Rows) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	r := page.Rows[0]
	if r.ID != "api-key:r9" || r.Harness != "api-key" || r.Session != "ai-jobs" || r.Phase != usage.UsageOther || r.Model != "m-1" || r.Item != "ACME-1" ||
		r.Machine != "mbp" || r.Tokens != (usage.TokenCounts{Input: 6, Output: 3, CacheRead: 4}) {
		t.Fatalf("%+v", r)
	}
}
