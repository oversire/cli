package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"
)

func TestMCPKeyCommands(t *testing.T) {
	const (
		made = `{"name":"laptop","madeAt":"2026-12-24T10:00:00Z","key":"ovs_mcp_sample"}`
		page = `{"tools":41,"url":"http://mbp:7690/v1/mcp","localUrl":"http://127.0.0.1:7690/v1/mcp",
			"keys":[{"name":"laptop","madeAt":"2026-12-24T10:00:00Z"}]}`
		none = `{"tools":41,"localUrl":"http://127.0.0.1:7690/v1/mcp","keys":[]}`
	)
	for _, tc := range []struct {
		args, agent, answer string
		call                string // the call that the daemon gets; empty: none
		out                 []string
		exit                int
	}{
		{args: "key add laptop", answer: made, call: `POST /v1/mcp-keys {"name":"laptop"}`,
			out: []string{"ovs_mcp_sample\nThis is the key laptop. It shows one time."}},
		{args: "key add laptop --json", answer: made, call: `POST /v1/mcp-keys {"name":"laptop"}`,
			out: []string{`"key": "ovs_mcp_sample"`}},
		{args: "key add laptop", agent: "s1", answer: made, call: `POST /v1/mcp-keys {"name":"laptop"} agent/s1`},
		{args: "key ls", answer: page, call: "GET /v1/mcp-keys ",
			out: []string{"Address for other machines: http://mbp:7690/v1/mcp", "Address on this machine: http://127.0.0.1:7690/v1/mcp", "laptop  2026-12-24  never"}},
		{args: "key ls", answer: none, call: "GET /v1/mcp-keys ", out: []string{"No access key."}},
		{args: "key rm laptop", answer: `{"ok":true}`, call: "DELETE /v1/mcp-keys/laptop ", out: []string{"The key laptop is removed."}},
		{args: "key", exit: 2},
		{args: "key add", exit: 2},
		{args: "key rm a b", exit: 2},
		{args: "key new laptop", exit: 2},
		{args: "tools", exit: 2},
	} {
		t.Run(tc.args+" "+tc.agent, func(t *testing.T) {
			c, out, _ := testCLI(t, "")
			c.getenv = func(k string) string { return map[string]string{"OVERSIRE_SESSION": tc.agent}[k] }
			call := ""
			fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				call = strings.TrimSpace(r.Method + " " + r.URL.Path + " " + string(body) + " " + r.Header.Get(app.AgentHeader))
				_, _ = io.WriteString(w, tc.answer)
			}))
			err := c.Dispatch(context.Background(), append([]string{"mcp"}, strings.Fields(tc.args)...))
			exit, ok := errors.AsType[*ExitError](err)
			if tc.exit == 0 && err != nil || tc.exit != 0 && (!ok || exit.Code != tc.exit) {
				t.Fatal(err)
			}
			if call != strings.TrimSpace(tc.call) {
				t.Fatalf("call %q", call)
			}
			for _, want := range tc.out {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("no %q in\n%s", want, out)
				}
			}
		})
	}
}
