package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	webserver "github.com/oversire/cli/internal/server"
)

func answerWith(app *fakeApp, status coreapp.AppCallStatus, summary, data string) {
	app.answer = func(call appCall) coreapp.AppCallResult {
		return coreapp.AppCallResult{ID: call.ID, Status: status, Summary: summary, Data: json.RawMessage(data)}
	}
}

func exitCode(err error) int {
	if e, ok := errors.AsType[*ExitError](err); ok {
		return e.Code
	}
	return -1
}

func TestItemShowText(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "ACME-12: Fix login", `{"key":"ACME-12","markdown":"# Fix login\n\nBody\n"}`)
	if err := c.Dispatch(context.Background(), []string{"item", "show", "acme-12"}); err != nil {
		t.Fatal(err)
	}
	if want := "ACME-12: Fix login\n\n# Fix login\n\nBody\n"; out.String() != want {
		t.Fatalf("got %q", out)
	}
	if app.last(t).Action != "item.markdown" || app.args(t)["key"] != "ACME-12" {
		t.Fatal(app.last(t))
	}
}

func TestItemShowCommentsNote(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "ACME-12: Fix login", `{"key":"ACME-12","markdown":"# Fix login\n","commentsNote":"Big Timer did not answer. The comments are missing."}`)
	if err := c.Dispatch(context.Background(), []string{"item", "show", "ACME-12"}); err != nil {
		t.Fatal(err)
	}
	if want := "ACME-12: Fix login\n\n# Fix login\n\nBig Timer did not answer. The comments are missing.\n"; out.String() != want {
		t.Fatalf("got %q", out)
	}
}

func TestItemShowJSON(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	data := `{"key":"ACME-12","title":"Fix login","commentCount":2}`
	answerWith(app, coreapp.AppCallOK, "ACME-12: Fix login", data)
	if err := c.Dispatch(context.Background(), []string{"item", "show", "ACME-12", "--json"}); err != nil {
		t.Fatal(err)
	}
	var want, got any
	_ = json.Unmarshal([]byte(data), &want)
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !jsonEqual(want, got) {
		t.Fatalf("got %s", out)
	}
	if app.last(t).Action != "item.get" || app.args(t)["key"] != "ACME-12" {
		t.Fatal(app.last(t))
	}
}

func TestItemShowJSONNotOK(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallNotAllowed, "The app does not run item.get from the CLI.", "")
	err := c.Dispatch(context.Background(), []string{"item", "show", "ACME-12", "--json"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "does not run item.get") || out.Len() != 0 {
		t.Fatalf("%v %q", err, out)
	}
}

func TestItemShowProjectNumber(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	if err := c.Dispatch(context.Background(), []string{"item", "show", "12", "--project", "acme"}); err != nil {
		t.Fatal(err)
	}
	if app.args(t)["key"] != "ACME-12" {
		t.Fatal(app.last(t))
	}
	if err := c.Dispatch(context.Background(), []string{"item", "show", "acme-13", "--project", "acme"}); err != nil || app.args(t)["key"] != "ACME-13" {
		t.Fatal(err, app.last(t))
	}
}

func TestItemShowProjectMismatch(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	err := c.Dispatch(context.Background(), []string{"item", "show", "OTHER-1", "--project", "ACME"})
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "the key is not in project ACME") {
		t.Fatal(err)
	}
}

func TestItemShowBadUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	for _, args := range [][]string{{"item"}, {"item", "show"}, {"item", "frob"}, {"item", "show", "nokey"}} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemShowNoDaemonExit3(t *testing.T) {
	c, _, _ := testCLI(t, "")
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	err := c.Dispatch(context.Background(), []string{"item", "show", "ACME-1"})
	if exitCode(err) != 3 || !strings.Contains(err.Error(), "does not answer") {
		t.Fatal(err)
	}
}

func TestItemShowAgent(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	if err := c.Dispatch(context.Background(), []string{"item", "show", "ACME-1", "--harness", "codex", "--session", "s9"}); err != nil {
		t.Fatal(err)
	}
	if call := app.last(t); call.Agent != "codex s9" {
		t.Fatal(call)
	}
}

// runItem runs an item command against the fake app and gives the last call.
func runItem(t *testing.T, c *CLI, app *fakeApp, args ...string) (appCall, map[string]any, error) {
	t.Helper()
	err := c.Dispatch(context.Background(), args)
	if err != nil {
		return appCall{}, nil, err
	}
	return app.last(t), app.args(t), nil
}

func wantArgs(t *testing.T, action string, want map[string]any, call appCall, got map[string]any) {
	t.Helper()
	b, _ := json.Marshal(want)
	var w map[string]any
	_ = json.Unmarshal(b, &w)
	if call.Action != action || !reflect.DeepEqual(got, w) {
		t.Fatalf("%s %v, want %s %v", call.Action, got, action, w)
	}
}

func TestItemListArgsAndTable(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "9 items.", `{"total":9,"items":[
		{"key":"ACME-1","title":"Fix login","status":"In Progress","assignees":["Ann","Bo"]},
		{"key":"ACME-2","title":"Docs","status":"Todo","assignees":[]}]}`)
	call, got, err := runItem(t, c, app, "item", "list", "--project", "acme", "--epic", "Plan", "--group", "progress,review", "--mine", "--label", "bug",
		"--limit", "5")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.list", map[string]any{"project": "ACME", "epic": "Plan", "group": "progress,review", "assignee": "me", "label": "bug",
		"limit": 5}, call, got)
	for _, want := range []string{"KEY", "STATUS", "ASSIGNEES", "TITLE", "ACME-1", "Ann,Bo", "In Progress", "Fix login", "Showing 2 of 9."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

func TestItemSearch(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "3 results.", `{"items":[{"key":"ACME-1","title":"Fix login","status":"Todo"},{"key":"ACME-7","title":"Login page"}],"prs":[{"number":4,"title":"PR title"}],"runs":[],"sessions":[]}`)
	call, got, err := runItem(t, c, app, "item", "search", "login", "--project", "acme")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "search.all", map[string]any{"query": "login", "project": "ACME"}, call, got)
	if s := out.String(); !strings.Contains(s, "ACME-7") || !strings.Contains(s, "Fix login") || strings.Contains(s, "PR title") {
		t.Fatalf("got %q", s)
	}
}

func TestItemCreateBodyFromStdin(t *testing.T) {
	c, out, _ := testCLI(t, "# Spec\n")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "ACME-9 is made.", `{"key":"ACME-9"}`)
	call, got, err := runItem(t, c, app, "item", "create", "--project", "acme", "--title", "New", "--body-file", "-", "--status", "todo",
		"--priority", "high", "--parent", "3", "--label", "a", "--label", "b", "--epic", "Plan")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.create", map[string]any{"project": "ACME", "title": "New", "body": "# Spec\n", "status": "todo", "priority": "high",
		"parent": "ACME-3", "labels": []string{"a", "b"}, "epic": "Plan"}, call, got)
	// The test daemon has no links feature: only the app link.
	if !strings.HasSuffix(out.String(), "\nKey: ACME-9\nApp link: oversire://item/ACME-9\n") {
		t.Fatal(out)
	}
}

func TestItemCreateWorktreeFlags(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	c.wd = t.TempDir()
	answerWith(app, coreapp.AppCallOK, "ACME-9 is made.", `{"key":"ACME-9"}`)
	call, got, err := runItem(t, c, app, "item", "create", "--project", "acme", "--title", "New", "--parent", "3", "--worktree", "here", "--share-parent-group")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.create", map[string]any{"project": "ACME", "title": "New", "parent": "ACME-3", "worktree": c.wd, "machine": c.machine(),
		"shareParentGroup": true}, call, got)
	call, got, err = runItem(t, c, app, "item", "create", "--project", "acme", "--title", "New", "--worktree", "work/{key}")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.create", map[string]any{"project": "ACME", "title": "New", "worktree": "work/{key}"}, call, got)
}

func TestItemCreatePrintsWorktree(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	dir := filepath.Join(t.TempDir(), ".wt", "acme-9")
	data, _ := json.Marshal(map[string]any{"key": "ACME-9", "worktree": map[string]any{"group": ".wt/acme-9", "machine": c.machine(), "branch": "acme-9",
		"parent": "ACME-3", "dir": dir, "root": "/w", "mode": "own"}})
	answerWith(app, coreapp.AppCallOK, "ACME-9 is made.", string(data))
	if _, _, err := runItem(t, c, app, "item", "create", "--project", "acme", "--title", "New", "--make-group"); err != nil {
		t.Fatal(err)
	}
	want := "ACME-9 is made.\nKey: ACME-9\nWorktree: .wt/acme-9 on " + c.machine() + "\nBranch: acme-9\nReview in: ACME-3\nApp link: oversire://item/ACME-9\n"
	if out.String() != want {
		t.Fatalf("got %q", out)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatal("--make-group made no folder", err)
	}
}

func TestItemBind(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "ACME-4 works in /x on mbp.", `{"worktree":{"group":"/x","machine":"mbp","branch":""}}`)
	dir := t.TempDir()
	call, got, err := runItem(t, c, app, "item", "bind", "acme-4", "--worktree", dir)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.bindWorktree", map[string]any{"key": "ACME-4", "worktree": dir, "machine": c.machine()}, call, got)
	if out.String() != "ACME-4 works in /x on mbp.\nWorktree: /x on mbp\n" {
		t.Fatalf("got %q", out)
	}
	if err := c.Dispatch(context.Background(), []string{"item", "bind"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestItemCreateUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	for _, args := range [][]string{{"item", "create", "--title", "T"}, {"item", "create", "--project", "acme"}, {"item", "create", "--project", "acme", "--title", "T", "x"}} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemEditTitleOnlyUsesUpdate(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "edit", "acme-1", "--title", "New title")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.update", map[string]any{"key": "ACME-1", "title": "New title"}, call, got)
	if err := c.Dispatch(context.Background(), []string{"item", "edit", "acme-1"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestItemEditBodyUsesEdit(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	file := filepath.Join(t.TempDir(), "b.md")
	_ = os.WriteFile(file, []byte("New body"), 0o600)
	call, got, err := runItem(t, c, app, "item", "edit", "acme-1", "--body-file", file, "--title", "T")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.edit", map[string]any{"key": "ACME-1", "title": "T", "body": "New body"}, call, got)
}

func TestItemStatusStartDoneReopen(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	for _, tc := range []struct {
		args   []string
		action string
		want   map[string]any
	}{
		{[]string{"item", "status", "acme-1", "In Review"}, "item.setStatus", map[string]any{"key": "ACME-1", "status": "In Review", "force": false}},
		{[]string{"item", "done", "acme-1", "--force"}, "item.setStatus", map[string]any{"key": "ACME-1", "status": "done", "force": true}},
		{[]string{"item", "start", "acme-1"}, "item.start", map[string]any{"key": "ACME-1"}},
		{[]string{"item", "reopen", "acme-1"}, "item.reopen", map[string]any{"key": "ACME-1"}},
		{[]string{"item", "priority", "acme-1", "high"}, "item.setPriority", map[string]any{"key": "ACME-1", "priority": "high"}},
		{[]string{"item", "send", "acme-1"}, "item.sendChanges", map[string]any{"key": "ACME-1"}},
		{[]string{"item", "send", "acme-1", "1800"}, "item.sendChanges", map[string]any{"key": "ACME-1", "change": "1800"}},
		{[]string{"item", "drop-change", "acme-1", "1800"}, "item.dropChange", map[string]any{"key": "ACME-1", "change": "1800"}},
		{[]string{"item", "send", "--epic", "3fa2c1"}, "item.sendChanges", map[string]any{"epic": "3fa2c1"}},
		{[]string{"item", "drop-change", "--epic", "3fa2c1", "1800"}, "item.dropChange", map[string]any{"epic": "3fa2c1", "change": "1800"}},
	} {
		call, got, err := runItem(t, c, app, tc.args...)
		if err != nil {
			t.Fatal(tc.args, err)
		}
		wantArgs(t, tc.action, tc.want, call, got)
	}
}

func TestItemAssign(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "assign", "acme-1", "--me")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.assignMe", map[string]any{"key": "ACME-1"}, call, got)
	call, got, _ = runItem(t, c, app, "item", "assign", "acme-1", "alice", "bob")
	wantArgs(t, "item.assign", map[string]any{"key": "ACME-1", "people": []string{"alice", "bob"}}, call, got)
	call, got, _ = runItem(t, c, app, "item", "assign", "acme-1", "--none")
	wantArgs(t, "item.assign", map[string]any{"key": "ACME-1", "people": []string{}}, call, got)
	for _, args := range [][]string{{"item", "assign", "acme-1", "--me", "alice"}, {"item", "assign", "acme-1"}, {"item", "assign", "acme-1", "--none", "alice"}} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemRelateFlags(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	for flag, kind := range map[string]string{"--blocks": "blocks", "--blocked-by": "blockedBy", "--relates-to": "relatesTo", "--duplicate-of": "duplicate"} {
		call, got, err := runItem(t, c, app, "item", "relate", "acme-1", flag, "acme-2")
		if err != nil {
			t.Fatal(flag, err)
		}
		wantArgs(t, "item.relate", map[string]any{"key": "ACME-1", "kind": kind, "other": "ACME-2"}, call, got)
	}
	call, got, _ := runItem(t, c, app, "item", "relate", "acme-1", "--blocks", "acme-2", "--remove")
	wantArgs(t, "item.relate", map[string]any{"key": "ACME-1", "kind": "blocks", "other": "ACME-2", "remove": true}, call, got)
	if err := c.Dispatch(context.Background(), []string{"item", "relate", "acme-1"}); exitCode(err) != 2 {
		t.Error(err)
	}
}

func TestItemParentNone(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "parent", "acme-2", "none")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.update", map[string]any{"key": "ACME-2", "parent": ""}, call, got)
	call, got, _ = runItem(t, c, app, "item", "parent", "acme-2", "acme-1")
	wantArgs(t, "item.update", map[string]any{"key": "ACME-2", "parent": "ACME-1"}, call, got)
}

func TestItemLink(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "link", "acme-1", "https://example.com/x", "--title", "Doc")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.link", map[string]any{"key": "ACME-1", "url": "https://example.com/x", "title": "Doc"}, call, got)
	for _, u := range []string{"example.com", "ftp://example.com"} {
		if err := c.Dispatch(context.Background(), []string{"item", "link", "acme-1", u}); exitCode(err) != 2 {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestItemAttach(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	file := filepath.Join(t.TempDir(), "note.txt")
	_ = os.WriteFile(file, []byte("hello"), 0o600)
	call, got, err := runItem(t, c, app, "item", "attach", "acme-1", file)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.attach", map[string]any{"key": "ACME-1", "name": "note.txt", "mimeType": "text/plain", "data": "aGVsbG8="}, call, got)
	call, got, _ = runItem(t, c, app, "item", "attach", "acme-1", file, "--name", "other.txt")
	if got["name"] != "other.txt" || call.Action != "item.attach" {
		t.Fatal(got)
	}
}

func TestItemAttachTooLarge(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	file := filepath.Join(t.TempDir(), "big.bin")
	f, _ := os.Create(file)
	_ = f.Truncate(101 << 20)
	f.Close()
	err := c.Dispatch(context.Background(), []string{"item", "attach", "acme-1", file})
	if exitCode(err) != 2 || !strings.Contains(err.Error(), "The file has 101 MB. The limit is 100 MB.") {
		t.Fatal(err)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if len(app.calls) != 0 {
		t.Fatal("a call went out")
	}
	if err := c.Dispatch(context.Background(), []string{"item", "attach", "acme-1", t.TempDir()}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}

func TestItemNotSupportedExit1(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallNotAllowed, "Big Timer has no links.", "")
	err := c.Dispatch(context.Background(), []string{"item", "link", "BT-1", "https://example.com"})
	if exitCode(err) != 1 || !strings.Contains(err.Error(), "Big Timer has no links.") || out.Len() != 0 {
		t.Fatalf("%v %q", err, out)
	}
}

func TestItemCommentEmptyBody(t *testing.T) {
	c, _, _ := testCLI(t, "  \n")
	appDaemon(t, c)
	for _, args := range [][]string{{"item", "comment", "acme-1", "--body-file", "-"}, {"item", "comment", "acme-1"}} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemCommentSends(t *testing.T) {
	c, _, _ := testCLI(t, "Done in abc123.\n")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "comment", "acme-1", "--body-file", "-")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.comment", map[string]any{"key": "ACME-1", "body": "Done in abc123.\n"}, call, got)
}

func TestItemBatchReadsTheFile(t *testing.T) {
	calls := `[{"action":"item.start","args":{"key":"ACME-1"}}]`
	for name, in := range map[string]struct{ stdin, id string }{
		"list":   {calls, "from-the-flag"},
		"object": {`{"id":"from-the-file","calls":` + calls + `}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _ := testCLI(t, in.stdin)
			app := appDaemon(t, c)
			args := []string{"item", "batch", "--dry-run"}
			if in.id != "" {
				args = append(args, "--id", in.id)
			}
			call, got, err := runItem(t, c, app, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantArgs(t, "item.batch", map[string]any{"id": cmp.Or(in.id, "from-the-file"), "dryRun": true,
				"calls": []any{map[string]any{"action": "item.start", "args": map[string]any{"key": "ACME-1"}}}}, call, got)
		})
	}
}

// TestItemBatchCommand runs one batch file with a body file and a file to upload.
func TestItemBatchCommand(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("body.md", "The text.")
	write("note.txt", "hello")
	const sum = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" // of "hello"
	file := write("calls.json", `[{"as":"a","action":"item.create","args":{"project":"ACME","title":"T","bodyFile":"body.md"}},
		{"action":"item.attach","args":{"key":"@a","files":["note.txt"]}}]`)
	c, out, _ := testCLI(t, "")
	var sent string
	app := appDaemon(t, c, webserver.Route{Pattern: "PUT /v1/item-files/{sha256}", Access: webserver.LoopbackOnly, Bytes: true,
		Handle: func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			sent = r.PathValue("sha256") + " " + string(b)
			w.WriteHeader(http.StatusCreated)
		}})
	run := func(status coreapp.AppCallStatus, data ...string) (string, []string, error) {
		out.Reset()
		var args []string
		app.answer = func(call appCall) coreapp.AppCallResult {
			args = append(args, string(call.Args))
			return coreapp.AppCallResult{ID: call.ID, Status: status, Summary: "1 call is not done.", Data: json.RawMessage(data[len(args)-1])}
		}
		err := c.Dispatch(context.Background(), []string{"item", "batch", file})
		return out.String(), args, err
	}

	// The command sends again while the daemon has more, with the same id and calls.
	text, first, err := run(coreapp.AppCallOK, `{"more":true,"results":[{"action":"item.create","status":"ok","key":"ACME-1"}]}`,
		`{"results":[{"as":"a","action":"item.create","status":"ok","key":"ACME-1"},{"action":"item.attach","status":"ok"}]}`)
	if err != nil || len(first) != 2 || first[0] != first[1] || !strings.Contains(text, "ACME-1") || !strings.Contains(text, "@a") {
		t.Fatalf("%v %v\n%s", err, first, text)
	}
	var got struct {
		ID    string
		Calls []struct{ Args map[string]any }
	}
	if err := json.Unmarshal([]byte(first[0]), &got); err != nil {
		t.Fatal(err)
	}
	wantFiles := []any{map[string]any{"name": "note.txt", "mimeType": "text/plain", "sha256": sum}}
	if sent != sum+" hello" || !strings.HasPrefix(got.ID, "cli-") || got.Calls[0].Args["body"] != "The text." ||
		got.Calls[0].Args["bodyFile"] != nil || !reflect.DeepEqual(got.Calls[1].Args["files"], wantFiles) {
		t.Fatalf("sent %q, call %s", sent, first[0])
	}

	// The same command again has the same id.
	text, again, err := run(coreapp.AppCallOK, `{"atomic":true,"replayed":true,"results":[]}`)
	if err != nil || again[0] != first[0] || text != "This batch was made before. Nothing changed.\n" {
		t.Fatalf("%v %q %s", err, text, again)
	}

	// A call that is not done: exit 1, and at a linked tracker the calls that are done.
	text, _, err = run(coreapp.AppCallFailed, `{"results":[{"action":"item.create","status":"ok","key":"ACME-1"},
		{"action":"item.attach","status":"failed","error":"No access."}]}`)
	if exitCode(err) != 1 || !strings.Contains(text, "No access.") || !strings.Contains(text, "These calls are done: 1.") {
		t.Fatalf("%v\n%s", err, text)
	}
}

func TestItemManyKeys(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call := func(action string, args map[string]any) map[string]any {
		return map[string]any{"action": action, "args": args}
	}
	status := func(key, s string) map[string]any {
		return call("item.setStatus", map[string]any{"key": key, "status": s, "force": false})
	}
	relate := func(kind, other string) map[string]any {
		return call("item.relate", map[string]any{"key": "ACME-1", "kind": kind, "other": other})
	}
	for _, tc := range []struct {
		args  string
		calls []any
	}{
		{"start acme-1 acme-2", []any{call("item.start", map[string]any{"key": "ACME-1"}), call("item.start", map[string]any{"key": "ACME-2"})}},
		{"done 1 2 --project acme", []any{status("ACME-1", "done"), status("ACME-2", "done")}},
		{"status acme-1 acme-2 review", []any{status("ACME-1", "review"), status("ACME-2", "review")}},
		{"relate acme-1 --blocks acme-2 --blocked-by acme-3 --blocks acme-4",
			[]any{relate("blocks", "ACME-2"), relate("blocks", "ACME-4"), relate("blockedBy", "ACME-3")}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			sent, got, err := runItem(t, c, app, append([]string{"item"}, strings.Fields(tc.args)...)...)
			if err != nil {
				t.Fatal(err)
			}
			if id, _ := got["id"].(string); !strings.HasPrefix(id, "cli-") {
				t.Fatal(got)
			}
			delete(got, "id")
			wantArgs(t, "item.batch", map[string]any{"calls": tc.calls, "dryRun": false}, sent, got)
		})
	}

	// An old home does not know keys, and has no route for file bytes.
	answerWith(app, coreapp.AppCallNotAllowed, "Give the key of an item, for example OVERSIRE-12.", "")
	big := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(big, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"item", "show", "acme-1", "acme-2"}, {"item", "attach", "acme-1", big, big}} {
		if err := c.Dispatch(context.Background(), args); err == nil || !strings.Contains(err.Error(), "Update oversire on the home.") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemLabelModes(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	for _, tc := range []struct {
		args []string
		want map[string]any
	}{
		{[]string{"item", "label", "acme-1", "--add", "bug", "ui"}, map[string]any{"key": "ACME-1", "add": []string{"bug", "ui"}}},
		{[]string{"item", "label", "acme-1", "bug", "--remove"}, map[string]any{"key": "ACME-1", "remove": []string{"bug"}}},
		{[]string{"item", "label", "acme-1", "--set", "Needs review", "bug"}, map[string]any{"key": "ACME-1", "labels": []string{"Needs review", "bug"}}},
		{[]string{"item", "label", "acme-1", "--none"}, map[string]any{"key": "ACME-1", "labels": []string{}}},
	} {
		call, got, err := runItem(t, c, app, tc.args...)
		if err != nil {
			t.Fatal(tc.args, err)
		}
		wantArgs(t, "item.setLabels", tc.want, call, got)
	}
}

func TestItemLabelUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	for _, args := range [][]string{
		{"item", "label", "acme-1", "bug"},
		{"item", "label", "acme-1", "--add"},
		{"item", "label", "acme-1", "--set"},
		{"item", "label", "acme-1", "--none", "bug"},
		{"item", "label", "acme-1", "--add", "--remove", "bug"},
		{"item", "label", "acme-1", "--add", "--none"},
		{"item", "label", "--add", "bug"},
	} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemAreas(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "areas", "acme-1", "api", "ui-kit", "v2")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.setAreas", map[string]any{"key": "ACME-1", "areas": []string{"api", "ui-kit", "v2"}}, call, got)
	call, got, _ = runItem(t, c, app, "item", "areas", "acme-1", "--none")
	wantArgs(t, "item.setAreas", map[string]any{"key": "ACME-1", "areas": []string{}}, call, got)
}

func TestItemAreasBad(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	for _, args := range [][]string{
		{"item", "areas", "acme-1"},
		{"item", "areas", "acme-1", "--none", "api"},
		{"item", "areas", "acme-1", "API"},
		{"item", "areas", "acme-1", "a_b"},
		{"item", "areas", "acme-1", strings.Repeat("a", 33)},
		{"item", "areas", "acme-1", "a", "b", "c", "d", "e", "f", "g"},
	} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	c2, _, _ := testCLI(t, "")
	app := appDaemon(t, c2)
	if _, _, err := runItem(t, c2, app, "item", "areas", "acme-1", strings.Repeat("a", 32), "a", "b", "c", "d", "e"); err != nil {
		t.Fatal("six areas of 32 characters are valid:", err)
	}
}

func TestItemDoneSubItems(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "done", "acme-1", "--sub-items")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.setStatus", map[string]any{"key": "ACME-1", "status": "done", "force": false, "subItems": true}, call, got)
	call, got, _ = runItem(t, c, app, "item", "status", "acme-1", "In Review", "--sub-items")
	wantArgs(t, "item.setStatus", map[string]any{"key": "ACME-1", "status": "In Review", "force": false, "subItems": true}, call, got)
}

func TestItemCreateDatesAndEstimate(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "create", "--project", "acme", "--title", "T", "--start", "2026-12-01", "--due", "2026-12-15", "--estimate", "M")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.create", map[string]any{"project": "ACME", "title": "T", "startDate": "2026-12-01", "dueDate": "2026-12-15", "estimate": "M"}, call, got)
}

func TestItemEditDueOnly(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	call, got, err := runItem(t, c, app, "item", "edit", "acme-1", "--due", "none")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.edit", map[string]any{"key": "ACME-1", "dueDate": "none"}, call, got)
}

func TestItemEditBodyAndDueOneCall(t *testing.T) {
	c, _, _ := testCLI(t, "")
	app := appDaemon(t, c)
	file := filepath.Join(t.TempDir(), "b.md")
	_ = os.WriteFile(file, []byte("New body"), 0o600)
	call, got, err := runItem(t, c, app, "item", "edit", "acme-1", "--body-file", file, "--due", "2026-12-15", "--estimate", "L")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.edit", map[string]any{"key": "ACME-1", "body": "New body", "dueDate": "2026-12-15", "estimate": "L"}, call, got)
}

func TestItemEditBadDateExit2(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	for _, args := range [][]string{
		{"item", "edit", "acme-1", "--due", "tomorrow"},
		{"item", "edit", "acme-1", "--start", "2026-13-01"},
		{"item", "create", "--project", "acme", "--title", "T", "--due", "none"},
		{"item", "list", "--created-since", "2026/01/01"},
	} {
		if err := c.Dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestItemListCreatedSince(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "1 item.", `{"total":1,"items":[{"key":"ACME-1","title":"Fix","status":"Todo","dueDate":"2026-12-15","estimate":"M"}]}`)
	call, got, err := runItem(t, c, app, "item", "list", "--created-since", "2026-11-01")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.list", map[string]any{"createdSince": "2026-11-01"}, call, got)
	for _, want := range []string{"DUE", "EST", "2026-12-15", "M"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

func TestItemHistoryText(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	answerWith(app, coreapp.AppCallOK, "2 entries.", `{"entries":[
		{"at":"2026-11-20T14:05:00Z","actor":"alice","kind":"status","text":"Status: Open → In progress","itemKey":"ACME-1"},
		{"at":"2026-11-20T15:00:00Z","actor":"","kind":"field","text":"Due: none → 2026-12-15","itemKey":"ACME-1"}]}`)
	call, got, err := runItem(t, c, app, "item", "history", "acme-1", "--limit", "5")
	if err != nil {
		t.Fatal(err)
	}
	wantArgs(t, "item.history", map[string]any{"key": "ACME-1", "limit": 5}, call, got)
	for _, want := range []string{"alice", "Status: Open → In progress", "Due: none → 2026-12-15"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

func TestItemHistoryNoDaemonExit3(t *testing.T) {
	c, _, _ := testCLI(t, "")
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	_ = c.paths.SaveConfig(config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: port}})
	if err := c.Dispatch(context.Background(), []string{"item", "history", "acme-1"}); exitCode(err) != 3 {
		t.Fatal(err)
	}
}

func TestItemHistoryUsage(t *testing.T) {
	c, _, _ := testCLI(t, "")
	appDaemon(t, c)
	if err := c.Dispatch(context.Background(), []string{"item", "history"}); exitCode(err) != 2 {
		t.Fatal(err)
	}
}
