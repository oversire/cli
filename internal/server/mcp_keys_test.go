package server_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

// keyHome is a home with access keys and a table with one action for each rule of a key. ran gets the id of each
// action that ran, and args the args of the last one.
type keyHome struct {
	*home
	keys *server.MCPKeys
	ran  []string
	args string
}

func newKeyHome(t *testing.T) *keyHome {
	t.Helper()
	h := &keyHome{home: newHome(t)}
	book := server.NewActionBook(server.ActionOptions{Machine: "mbp", Log: slog.New(slog.DiscardHandler)})
	arg := func(name string, at server.ActionArgType) server.ActionArg {
		return server.ActionArg{Name: name, Type: at, Help: "The " + name + "."}
	}
	text := func(names ...string) []server.ActionArg {
		var out []server.ActionArg
		for _, n := range names {
			out = append(out, arg(n, server.ArgString))
		}
		return out
	}
	spec := func(id string, kind server.ActionKind, args ...server.ActionArg) server.Action {
		return server.Action{ID: id, Title: "Title of " + id, Help: "Help of " + id + ".", Kind: kind,
			Command: strings.ReplaceAll(id, ".", " "), Args: args,
			Run: func(_ context.Context, c server.Call) (server.Answer, error) {
				h.ran, h.args = append(h.ran, id), string(c.Args)
				return server.Answer{Summary: "by " + string(c.Who.Type) + " " + c.Who.Name + " " + c.Who.Via + "."}, nil
			}}
	}
	calls := arg("calls", server.ArgObjects)
	calls.Fields = []server.ActionArg{arg("action", server.ArgString), arg("args", server.ArgObject), arg("as", server.ArgString)}
	human := func(s server.Action) server.Action { s.HumanOnly = true; return s }
	atHome := func(s server.Action) server.Action { s.HostOnly = true; return s }
	book.Add(
		spec("item.show", server.ActionRead, text("key")...),
		spec("item.create", server.ActionChange, text("title", "worktree", "machine", "branch", "shareParentGroup")...),
		spec("item.attach", server.ActionChange, append(text("name", "data", "project", "id", "url"), arg("files", server.ArgObjects))...),
		spec("item.batch", server.ActionChange, calls),
		human(spec("item.markRead", server.ActionChange)),
		spec("item.bindWorktree", server.ActionChange, text("worktree")...),
		spec("ci.log", server.ActionRead, text("repo", "jobId")...),
		spec("pr.comment", server.ActionOutward, text("repo", "body")...),
		spec("status.hold", server.ActionChange, text("key", "result")...),
		spec("vendor.list", server.ActionRead),
		spec("vendor.run", server.ActionChange, text("cwd")...),
		atHome(spec("vendor.install", server.ActionChange)),
		atHome(spec("account.importScan", server.ActionRead)),
		spec("account.check", server.ActionRead),
		spec("conduct.preview", server.ActionRead, text("root")...),
		spec("repo.track", server.ActionSettings),
		spec("agent.test", server.ActionChange),
		spec("question.answer", server.ActionChange),
		human(spec("session.send", server.ActionOutward)),
		spec("runbook.approve", server.ActionChange),
		spec("autopilot.set", server.ActionChange),
	)
	h.srv.Handle(book.Routes()...)
	h.keys = h.newKeys()
	h.srv.Keys = h.keys
	h.srv.Handle(h.keys.Routes(book.Tools, h.srv)...)
	h.store.OnChange(h.keys.GroupChanged)
	return h
}

// keysGone waits until the file has no key: a change of the group deletes the keys in the background.
func (h *keyHome) keysGone() {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(h.dir, "mcp-keys.json"))
		if err == nil && !strings.Contains(string(b), "laptop") {
			break
		}
		if time.Now().After(deadline) {
			h.t.Fatal("the keys stay", string(b), err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *keyHome) newKeys() *server.MCPKeys {
	return server.NewMCPKeys(filepath.Join(h.dir, "mcp-keys.json"), h.store, &h.rows,
		slog.New(slog.NewTextHandler(&h.logs, nil)), func() time.Time { return h.now })
}

// make makes a key on loopback and gives its value.
func (h *keyHome) make(name string) string {
	h.t.Helper()
	r := h.want(h.send(loopHost, http.MethodPost, "/v1/mcp-keys", `{"name":"`+name+`"}`), http.StatusOK)
	var made fleet.MCPKeyMade
	if err := json.Unmarshal([]byte(r.body), &made); err != nil {
		h.t.Fatal(err)
	}
	if made.Name != name || !strings.HasPrefix(made.Key, "ovs_mcp_") || len(made.Key) != len("ovs_mcp_")+43 ||
		r.header.Get("Cache-Control") != "no-store" {
		h.t.Fatal(r.body, r.header)
	}
	return made.Key
}

func (h *keyHome) list() fleet.MCPServer {
	h.t.Helper()
	var out fleet.MCPServer
	r := h.want(h.send(loopHost, http.MethodGet, "/v1/mcp-keys", ""), http.StatusOK)
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// mcp sends one request of the MCP protocol to the address base with the key.
func (h *keyHome) mcp(base, key, method, params string, header ...string) webReply {
	h.t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
	return h.send(base, http.MethodPost, "/v1/mcp", body, append([]string{"Authorization", "Bearer " + key}, header...)...)
}

func toolCall(action, input string) string {
	family, name, _ := strings.Cut(action, ".")
	return `{"name":"` + family + `","arguments":{"action":"` + name + `","input":` + input + `}}`
}

func TestMCPKeyAccess(t *testing.T) {
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	t.Run("where a key opens", func(t *testing.T) {
		h := newKeyHome(t)
		key, gone := h.make("laptop"), h.make("gone")
		h.want(h.send(loopHost, http.MethodDelete, "/v1/mcp-keys/gone", ""), http.StatusOK)
		bearer := []string{"Authorization", "Bearer " + key}
		for _, tc := range []struct {
			name, base, method, path string
			header                   []string
			code                     int
		}{
			{"tailscale", tailHost, "POST", "/v1/mcp", bearer, 200},
			{"https", tlsHost, "POST", "/v1/mcp", bearer, 200},
			{"sessions", tailHost, "GET", "/v1/sessions", bearer, 401},
			{"sessions on https", tlsHost, "GET", "/v1/sessions", bearer, 401},
			{"an action", tailHost, "POST", "/v1/actions/item.show", bearer, 401},
			{"a read of an action", tailHost, "GET", "/v1/actions/item.show", bearer, 401},
			{"the action list", tailHost, "GET", "/v1/actions", bearer, 401},
			{"the key list", tailHost, "GET", "/v1/mcp-keys", bearer, 401},
			{"a new key", tailHost, "POST", "/v1/mcp-keys", bearer, 404},
			{"a new key on https", tlsHost, "POST", "/v1/mcp-keys", bearer, 404},
			{"a removal", tailHost, "DELETE", "/v1/mcp-keys/laptop", bearer, 404},
			{"an origin", tailHost, "POST", "/v1/mcp", append(bearer, "Origin", tailHost), 403},
			{"a browser fetch", tailHost, "POST", "/v1/mcp", append(bearer, "Sec-Fetch-Site", "same-origin"), 403},
			{"no key", tailHost, "POST", "/v1/mcp", nil, 401},
			{"a wrong key", tailHost, "POST", "/v1/mcp", []string{"Authorization", "Bearer " + key + "x"}, 401},
			{"the key with no scheme", tailHost, "POST", "/v1/mcp", []string{"Authorization", key}, 401},
			{"a removed key", tailHost, "POST", "/v1/mcp", []string{"Authorization", "Bearer " + gone}, 401},
			{"the key as a cookie", tailHost, "POST", "/v1/mcp", []string{"Cookie", "oversire_7690=" + key}, 403},
			{"the key as a cookie of a page", tailHost, "POST", "/v1/mcp", []string{"Cookie", "oversire_7690=" + key, "Origin", tailHost,
				"Sec-Fetch-Site", "same-origin", server.CSRFHeader, "1"}, 401},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h.t = t
				h.want(h.send(tc.base, tc.method, tc.path, ping, tc.header...), tc.code)
			})
		}
		h.t = t
		// Loopback takes no key, so a name of the tailnet in Host is refused there as for each caller.
		r := httptest.NewRequest(http.MethodPost, tailHost+"/v1/mcp", strings.NewReader(ping))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.loopback.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatal(w.Code, w.Body)
		}
		if len(h.ran) != 0 {
			t.Fatal(h.ran)
		}
	})

	t.Run("what a key runs", func(t *testing.T) {
		h := newKeyHome(t)
		key := h.make("mbp") // the name of the home does not make the key a CLI of the home
		const refused = "A key cannot run this. Use the oversire command on a paired machine."
		for _, tc := range []struct{ name, action, input, want string }{
			{"a read", "item.show", `{"key":"A-1"}`, ""},
			{"a change", "item.create", `{"title":"x"}`, ""},
			{"a change on https", "pr.comment", `{"repo":"oversire/cli","body":"x"}`, ""},
			{"a log", "ci.log", `{"repo":"oversire/cli","jobId":"42"}`, ""},
			{"a batch", "item.batch", `{"calls":[{"action":"item.create","args":{"title":"x"}}]}`, ""},
			// The action gets the value that the check read, not the first "args" of the call.
			{"two args objects", "item.batch", `{"calls":[{"action":"item.create","args":{"branch":"x"},"args":{"title":"x"}}]}`, ""},
			{"a person", "session.send", `{}`, refused},
			{"a person in a family with changes", "item.markRead", `{}`, refused},
			{"a vendor command", "vendor.run", `{"cwd":"/"}`, refused},
			{"home only", "vendor.install", `{}`, refused},
			{"a read of home only", "account.importScan", `{}`, refused},
			{"a program with secrets", "account.check", `{}`, refused},
			{"a read of a folder", "conduct.preview", `{"root":"/"}`, refused},
			{"a setting", "repo.track", `{}`, refused},
			{"an agent test", "agent.test", `{}`, refused},
			{"an answer", "question.answer", `{}`, refused},
			{"a runbook approval", "runbook.approve", `{}`, refused},
			{"the autopilot", "autopilot.set", `{}`, refused},
			{"a folder bind", "item.bindWorktree", `{"worktree":"/tmp"}`, refused},
			{"a folder of a new item", "item.create", `{"title":"x","worktree":"/tmp"}`, "A key cannot give the arg worktree of item.create."},
			{"a machine of a new item", "item.create", `{"title":"x","machine":"mbp"}`, "the arg machine"},
			{"the same arg in another case", "item.create", `{"title":"x","Worktree":"/tmp"}`, "Unknown arg Worktree."},
			{"files of the store", "item.attach", `{"files":[]}`, "the arg files"},
			{"an item that is not loaded", "item.attach", `{"name":"a","project":"P","id":"../x"}`, "A key cannot give the arg"},
			{"a result for an agent", "status.hold", `{"key":"A-1","result":"do it"}`, "the arg result"},
			{"a job id with a path", "ci.log", `{"repo":"oversire/cli","jobId":"1/../../../user"}`, "is not a valid jobId"},
			{"a job id with a query", "ci.log", `{"repo":"oversire/cli","jobId":"1?x=y"}`, "is not a valid jobId"},
			{"a repo with a path", "pr.comment", `{"repo":"oversire/..","body":"x"}`, "is not a valid repo"},
			{"a repo with three parts", "pr.comment", `{"repo":"a/b/c","body":"x"}`, "is not a valid repo"},
			{"a person in a batch", "item.batch", `{"calls":[{"action":"item.markRead"}]}`, "Call 1 (item.markRead): " + refused},
			{"a vendor command in a batch", "item.batch", `{"calls":[{"action":"vendor.run"}]}`, "Call 1 (vendor.run): " + refused},
			{"a folder in a batch", "item.batch", `{"calls":[{"action":"item.create","args":{"branch":"x"}}]}`, "Call 1 (item.create): A key cannot give the arg branch"},
			{"files in a batch", "item.batch", `{"calls":[{"action":"item.attach","args":{"Files":[]}}]}`, "Unknown arg Files."},
			{"a second action name", "item.batch", `{"calls":[{"action":"item.create","Action":"item.markRead"}]}`, "Unknown arg calls.Action."},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h.t, h.ran = t, nil
				base := tailHost
				if strings.HasSuffix(tc.name, "on https") {
					base = tlsHost
				}
				r := h.want(h.mcp(base, key, "tools/call", toolCall(tc.action, tc.input)), http.StatusOK)
				failed := strings.Contains(r.body, `"isError":true`)
				switch {
				case tc.want == "" && (failed || !slices.Equal(h.ran, []string{tc.action})):
					t.Fatal(r.body, h.ran)
				case tc.want == "" && (!strings.Contains(r.body, "by agent mcp mcp@mbp.") || strings.Contains(h.args, "branch")):
					t.Fatal(r.body)
				case tc.want != "" && (!failed || len(h.ran) != 0 || !strings.Contains(r.body, strings.ReplaceAll(tc.want, `"`, `\"`))):
					t.Fatal(r.body, h.ran)
				}
			})
		}
	})

	t.Run("what a key sees", func(t *testing.T) {
		h := newKeyHome(t)
		key := h.make("laptop")
		r := h.want(h.mcp(tailHost, key, "tools/list", `{}`), http.StatusOK)
		var list struct {
			Result struct {
				Tools []struct {
					Name        string `json:"name"`
					InputSchema struct {
						Properties struct {
							Action struct {
								Enum []string `json:"enum"`
							} `json:"action"`
						} `json:"properties"`
					} `json:"inputSchema"`
				} `json:"tools"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(r.body), &list); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, tool := range list.Result.Tools {
			got = append(got, tool.Name+": "+strings.Join(tool.InputSchema.Properties.Action.Enum, " "))
		}
		want := []string{"ci: docs log", "item: docs attach batch create show", "pr: docs comment", "status: docs hold", "vendor: docs list"}
		if !slices.Equal(got, want) {
			t.Fatal(got)
		}
		docs := h.want(h.mcp(tailHost, key, "tools/call", `{"name":"vendor","arguments":{"action":"docs"}}`), http.StatusOK)
		if !strings.Contains(docs.body, "Help of vendor.list.") || strings.Contains(docs.body, "vendor.run") {
			t.Fatal(docs.body)
		}
	})

	t.Run("the home moves", func(t *testing.T) {
		h := newKeyHome(t)
		key := h.make("laptop")
		h.moveHome()
		h.want(h.mcp(tailHost, key, "ping", `{}`), http.StatusUnauthorized)
		// The change of the home deletes the keys, so the key stays dead when the home comes back.
		h.keysGone()
		if err := h.store.RecoverHome("mini", "mbp"); err != nil {
			t.Fatal(err)
		}
		h.want(h.mcp(tailHost, key, "ping", `{}`), http.StatusUnauthorized)
		if got := h.list().Keys; len(got) != 0 {
			t.Fatal(got)
		}
	})

	t.Run("a new group", func(t *testing.T) {
		h := newKeyHome(t)
		key := h.make("laptop")
		if err := h.store.Reset(); err != nil {
			t.Fatal(err)
		}
		h.want(h.mcp(tailHost, key, "ping", `{}`), http.StatusUnauthorized)
		h.keysGone()
	})
}

func TestMCPKeys(t *testing.T) {
	h := newKeyHome(t)
	path := filepath.Join(h.dir, "mcp-keys.json")
	file := func() string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	got := h.list()
	if got.URL != "http://mbp.tail1.ts.net:7690/v1/mcp" || got.LocalURL != "http://127.0.0.1:7690/v1/mcp" || got.Tools == 0 || len(got.Keys) != 0 {
		t.Fatal(got)
	}
	start := h.now
	key := h.make("laptop")
	got = h.list()
	if len(got.Keys) != 1 || got.Keys[0].Name != "laptop" || !got.Keys[0].MadeAt.Equal(start) || got.Keys[0].LastUsed != nil {
		t.Fatal(got.Keys)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatal(st, err)
	}

	for _, tc := range []struct {
		name, method, path, body string
		header                   []string
		code                     int
		want                     string
	}{
		{"a space", "POST", "/v1/mcp-keys", `{"name":"a b"}`, nil, 400, "Give a name of 1 to 40"},
		{"two dots", "POST", "/v1/mcp-keys", `{"name":".."}`, nil, 400, "Give a name of 1 to 40"},
		{"too long", "POST", "/v1/mcp-keys", `{"name":"` + strings.Repeat("a", 41) + `"}`, nil, 400, "Give a name of 1 to 40"},
		{"the name in use", "POST", "/v1/mcp-keys", `{"name":"laptop"}`, nil, 409, "A key has the name laptop."},
		{"an unknown key", "DELETE", "/v1/mcp-keys/desk", "", nil, 404, "No key desk."},
		{"an agent makes", "POST", "/v1/mcp-keys", `{"name":"desk"}`, []string{app.AgentHeader, "claude/1"}, 403, "Only a person"},
		{"an agent removes", "DELETE", "/v1/mcp-keys/laptop", "", []string{app.AgentHeader, "claude/1"}, 403, "Only a person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.t = t
			r := h.want(h.send(loopHost, tc.method, tc.path, tc.body, tc.header...), tc.code)
			if !strings.Contains(r.body, tc.want) {
				t.Fatal(r.body)
			}
		})
	}
	h.t = t

	// The last use moves with each call. The file changes at most one time in 5 minutes.
	use := func(after time.Duration) {
		h.now = start.Add(after)
		h.want(h.mcp(tailHost, key, "ping", `{}`), http.StatusOK)
		if last := h.list().Keys[0].LastUsed; last == nil || !last.Equal(h.now) {
			t.Fatal(last, h.now)
		}
	}
	use(time.Minute)
	if strings.Contains(file(), "lastUsed") {
		t.Fatal(file())
	}
	use(5 * time.Minute)
	if !strings.Contains(file(), `"lastUsed": "2026-12-24T10:05:00Z"`) {
		t.Fatal(file())
	}
	use(9 * time.Minute)
	if !strings.Contains(file(), `"lastUsed": "2026-12-24T10:05:00Z"`) {
		t.Fatal(file())
	}

	list := h.want(h.send(loopHost, http.MethodGet, "/v1/mcp-keys", ""), http.StatusOK).body
	secret := strings.TrimPrefix(key, "ovs_mcp_")
	for where, text := range map[string]string{"the list": list, "the file": file(), "the log": h.logs.String()} {
		if strings.Contains(text, secret) {
			t.Error("the value of the key is in " + where)
		}
	}

	// A daemon that starts again knows the key.
	if c, ok := h.newKeys().Verify(key); !ok || c.Name != "laptop" || c.Via() != "mcp@laptop" || c.Trusted() || c.Local() {
		t.Fatal(c, ok)
	}

	h.want(h.send(loopHost, http.MethodDelete, "/v1/mcp-keys/laptop", ""), http.StatusOK)
	h.want(h.mcp(tailHost, key, "ping", `{}`), http.StatusUnauthorized)
	h.make("laptop") // a name can come again, with rows of its own

	cat, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, d := range h.rows {
		d.Actor = "oversire" // the capture writer sets it
		if p := cat.Problems(d); len(p) > 0 {
			t.Error(p)
		}
		if raw, _ := json.Marshal(d); strings.Contains(string(raw), secret) {
			t.Error("the value of the key is in a row")
		}
		ids[d.ID] = true
	}
	if want := []string{"device.paired", "device.revoked", "device.paired"}; !slices.Equal(h.rows.kinds(), want) || len(ids) != 3 {
		t.Fatal(h.rows.kinds(), ids)
	}

	h.moveHome()
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/v1/mcp-keys", `{"name":"desk"}`}, {"DELETE", "/v1/mcp-keys/laptop", ""},
	} {
		if r := h.want(h.send(loopHost, tc.method, tc.path, tc.body), http.StatusConflict); !strings.Contains(r.body, "Run this on mini.") {
			t.Fatal(r.body)
		}
	}
	if got := h.list(); got.URL != "" || len(got.Keys) != 0 {
		t.Fatal(got)
	}
	h.keysGone()
}
