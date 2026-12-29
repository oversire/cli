package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	webserver "github.com/oversire/cli/internal/server"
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

const (
	mcpInit = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	mcpPing = `{"jsonrpc":"2.0","id":"a","method":"ping"}`
	mcpNote = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	mcpCall = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{}}`
)

// rpcLines gives the lines of stdout. Each one must be a JSON-RPC message.
func rpcLines(t *testing.T, out string) []string {
	t.Helper()
	var lines []string
	for line := range strings.Lines(out) {
		var m struct{ JSONRPC string }
		if err := json.Unmarshal([]byte(line), &m); err != nil || m.JSONRPC != "2.0" {
			t.Fatalf("stdout has %q", line)
		}
		lines = append(lines, strings.TrimSuffix(line, "\n"))
	}
	return lines
}

func TestMCPBridge(t *testing.T) {
	refused := func(id, msg string) string {
		return `{"error":{"code":-32000,"message":"` + msg + `"},"id":` + id + `,"jsonrpc":"2.0"}`
	}
	for _, tc := range []struct {
		name, in, agent string
		status          int    // of the stub; 0 is 200, or 202 for a message that is not a request
		typ, body       string // of the stub
		down            bool   // no daemon
		out             []string
		errOut          string
		calls           []string // method, session and agent of each call
	}{
		{name: "a request", in: mcpPing + "\n\n", body: "{\n \"jsonrpc\": \"2.0\",\n \"id\": \"a\",\n \"result\": {}\n}\n",
			out: []string{`{"jsonrpc":"2.0","id":"a","result":{}}`}, calls: []string{"ping  "}},
		{name: "a notification", in: mcpNote, calls: []string{"notifications/initialized  "}},
		{name: "a response of the client", in: `{"jsonrpc":"2.0","id":7,"result":{}}`, calls: []string{"  "}},
		{name: "401", in: mcpPing, status: 401, body: `{"error":"unauthorized"}`, out: []string{refused(`"a"`, "unauthorized")}},
		{name: "403", in: mcpPing, status: 403, body: `{"error":"no"}`, out: []string{refused(`"a"`, "no")}},
		{name: "404", in: mcpPing, status: 404, body: `gone`, out: []string{refused(`"a"`, "The daemon answered 404 Not Found: gone")}},
		{name: "413", in: mcpPing, status: 413, body: `{"error":"The call is too large."}`, out: []string{refused(`"a"`, "The call is too large.")}},
		{name: "500", in: mcpPing, status: 500, body: `{"error":"broken"}`, out: []string{refused(`"a"`, "broken")}},
		{name: "a failed notification", in: mcpNote, status: 500, body: `{"error":"broken"}`, errOut: "oversire mcp: broken\n"},
		{name: "no daemon", in: mcpPing, down: true, out: []string{`"id":"a"`, "The daemon does not answer on"}},
		{name: "a line that is not JSON", in: "hello\n", calls: []string{},
			out: []string{`{"error":{"code":-32700,"message":"The line is not JSON."},"id":null,"jsonrpc":"2.0"}`}},
		{name: "a stream answer", in: mcpPing, typ: "text/event-stream", body: "data: {}", out: []string{`"id":"a"`, `text/event-stream`}},
		{name: "a stream answer to a notification", in: mcpNote, status: 200, typ: "text/event-stream", body: "data: {}",
			errOut: "text/event-stream"},
		{name: "a JSON answer that is cut", in: mcpPing, body: `{"jsonrpc":`, out: []string{`"id":"a"`, "is not JSON"}},
		{name: "the session of initialize", in: mcpInit + "\n" + mcpPing, body: `{"jsonrpc":"2.0","id":1,"result":{}}`,
			out:   []string{`{"jsonrpc":"2.0","id":1,"result":{}}`, `{"jsonrpc":"2.0","id":1,"result":{}}`},
			calls: []string{"initialize  ", "ping claude.ab "}},
		{name: "an agent session", in: mcpNote, agent: "s1", calls: []string{"notifications/initialized  agent/s1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := testCLI(t, tc.in)
			c.getenv = func(k string) string { return map[string]string{"OVERSIRE_SESSION": tc.agent}[k] }
			var errOut strings.Builder
			c.errOut = &errOut
			var mu sync.Mutex
			var calls []string
			fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var m mcpMessage
				_ = json.NewDecoder(r.Body).Decode(&m)
				mu.Lock()
				calls = append(calls, m.Method+" "+r.Header.Get(mcpSessionHeader)+" "+r.Header.Get(app.AgentHeader))
				mu.Unlock()
				status := tc.status
				if status == 0 && (m.ID == nil || m.Method == "") {
					status = http.StatusAccepted
				}
				if m.Method == "initialize" {
					w.Header().Set(mcpSessionHeader, "claude.ab")
				}
				w.Header().Set("Content-Type", cmp.Or(tc.typ, "application/json"))
				w.WriteHeader(cmp.Or(status, http.StatusOK))
				_, _ = io.WriteString(w, tc.body)
			}))
			if tc.down {
				closedPort(t, c)
			}
			if err := c.Dispatch(context.Background(), []string{"mcp"}); err != nil {
				t.Fatal(err)
			}
			lines := rpcLines(t, out.String())
			if tc.down || tc.typ != "" && len(tc.out) > 0 || tc.name == "a JSON answer that is cut" {
				for _, want := range tc.out { // parts of one line
					if len(lines) != 1 || !strings.Contains(lines[0], want) {
						t.Fatalf("no %q in %q", want, lines)
					}
				}
			} else if !slices.Equal(lines, tc.out) {
				t.Fatalf("stdout %q", lines)
			}
			if tc.errOut == "" && errOut.Len() > 0 || !strings.Contains(errOut.String(), tc.errOut) {
				t.Fatalf("stderr %q", errOut.String())
			}
			if tc.calls != nil && !slices.Equal(calls, tc.calls) {
				t.Fatalf("calls %q", calls)
			}
		})
	}

	// The end of stdin comes while a long call is open. A second call gets its answer first.
	t.Run("two requests at one time", func(t *testing.T) {
		c, _, _ := testCLI(t, mcpCall+"\n"+mcpPing+"\n")
		stdout, w := io.Pipe()
		c.out = w
		release := make(chan struct{})
		fakeDaemon(t, c, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var m mcpMessage
			_ = json.NewDecoder(r.Body).Decode(&m)
			if m.Method == "tools/call" {
				<-release
			}
			webserver.WriteJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": m.ID})
		}))
		done := make(chan error, 1)
		go func() {
			done <- c.Dispatch(context.Background(), []string{"mcp"})
			_ = w.Close()
		}()
		lines := bufio.NewReader(stdout)
		first, _ := lines.ReadString('\n')
		close(release)
		rest, _ := io.ReadAll(lines)
		got := rpcLines(t, first+string(rest))
		if want := []string{`{"id":"a","jsonrpc":"2.0"}`, `{"id":2,"jsonrpc":"2.0"}`}; !slices.Equal(got, want) {
			t.Fatalf("stdout %q", got)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})

	// SIGTERM and Ctrl-C cancel the context.
	t.Run("a cancel while stdin is open", func(t *testing.T) {
		c, out, _ := testCLI(t, "")
		stdin, w := io.Pipe()
		t.Cleanup(func() { _ = w.Close() })
		c.in = stdin
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		done := make(chan error, 1)
		go func() { done <- c.Dispatch(ctx, []string{"mcp"}) }()
		select {
		case err := <-done:
			if err != nil || out.Len() > 0 {
				t.Fatal(err, out)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("it waits for stdin")
		}
	})

	t.Run("a paired CLI", func(t *testing.T) {
		ft := newFakeTarget(t, webserver.Route{Pattern: "POST /v1/mcp", Access: webserver.Member,
			Handle: func(w http.ResponseWriter, _ *http.Request) {
				webserver.WriteJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": "a"})
			}})
		c, out := clientCLI(t, "")
		link := pairByCode(t, c, ft)
		out.Reset()
		c.in = strings.NewReader(mcpPing)
		if err := c.Dispatch(context.Background(), []string{"mcp"}); err != nil {
			t.Fatal(err)
		}
		token, err := c.clientSecrets().Get(context.Background(), link.Device)
		if err != nil {
			t.Fatal(err)
		}
		if got := rpcLines(t, out.String()); len(got) != 1 || !slices.Equal(ft.calls(), []string{"POST /v1/mcp"}) ||
			!slices.Equal(ft.auth, []string{"Bearer " + token}) {
			t.Fatal(got, ft.calls())
		}
	})
}
