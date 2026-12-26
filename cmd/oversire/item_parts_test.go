package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

func init() {
	coverRoute("GET /v1/item-files/{id}", "item attachment get")
}

func TestItemPartCommands(t *testing.T) {
	for _, tc := range []struct {
		args         []string
		data         string
		action, sent string
		want         string // part of the output
	}{
		{[]string{"item", "attachment", "ls", "fake-1"}, `[{"id":"f1","name":"a.txt","size":5,"at":"2026-12-25T10:00:00Z"}]`,
			"item.attachments", `{"key":"FAKE-1"}`, "f1  5  2026-12-25T10:00:00Z  a.txt"},
		{[]string{"item", "attachment", "rm", "fake-1", "f1"}, `null`, "item.removeAttachment", `{"id":"f1","key":"FAKE-1"}`, "ok."},
		{[]string{"item", "comments", "1", "--project", "fake"}, `[{"id":"c1","author":"Fritz","agent":"claude s1","at":"now","body":"Done."}]`,
			"item.comments", `{"key":"FAKE-1"}`, "c1  Fritz (claude s1)  now\nDone."},
		{[]string{"item", "comment", "edit", "fake-1", "c1", "--body-file", "-"}, `null`,
			"item.editComment", `{"body":"notes","id":"c1","key":"FAKE-1"}`, "ok."},
		{[]string{"item", "comment", "rm", "fake-1", "c1"}, `null`, "item.deleteComment", `{"id":"c1","key":"FAKE-1"}`, "ok."},
		{[]string{"item", "links", "fake-1"}, `["https://x.test/1"]`, "item.links", `{"key":"FAKE-1"}`, "https://x.test/1"},
		{[]string{"item", "unlink", "fake-1", "https://x.test/1"}, `null`,
			"item.removeLink", `{"key":"FAKE-1","url":"https://x.test/1"}`, "ok."},
		{[]string{"item", "archive", "fake-1", "--undo"}, `null`, "item.archive", `{"key":"FAKE-1","on":false}`, "ok."},
		{[]string{"item", "delete", "fake-1"}, `null`, "item.delete", `{"key":"FAKE-1"}`, "ok."},
		{[]string{"item", "restore", "fake-1"}, `null`, "item.restore", `{"key":"FAKE-1"}`, "ok."},
		{[]string{"item", "edit", "fake-1", "--title", "New", "--revision", "4"}, `null`,
			"item.update", `{"key":"FAKE-1","revision":4,"title":"New"}`, "ok."},
		{[]string{"item", "edit", "fake-1", "--body-file", "-", "--revision", "4"}, `null`,
			"item.edit", `{"body":"notes","key":"FAKE-1","revision":4}`, "ok."},
		{[]string{"project", "create", "new", "--name", "New one"}, `null`, "project.create", `{"key":"new","name":"New one"}`, "ok."},
		{[]string{"project", "archive", "NEW", "--undo"}, `null`, "project.archive", `{"on":false,"project":"NEW"}`, "ok."},
		{[]string{"project", "statuses", "FAKE", "--add", "Later", "--group", "backlog"}, `null`,
			"project.addStatus", `{"group":"backlog","name":"Later","project":"FAKE"}`, "ok."},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			c, out, _ := testCLI(t, "notes")
			app := appDaemon(t, c)
			answerWith(app, wire.AppCallOK, "ok.", tc.data)
			if err := c.dispatch(context.Background(), tc.args); err != nil {
				t.Fatal(err)
			}
			call := app.last(t)
			if call.Action != tc.action || string(call.Args) != tc.sent || !strings.Contains(out.String(), tc.want) {
				t.Errorf("%s %s\n%s", call.Action, call.Args, out)
			}
		})
	}
}

// A key that fails does not stop the others.
func TestItemPartsManyKeys(t *testing.T) {
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c)
	app.answer = func(call appCall) wire.AppCallResult {
		if strings.Contains(string(call.Args), "FAKE-1") {
			return wire.AppCallResult{ID: call.ID, Status: wire.AppCallNotAllowed, Summary: "FAKE-1 has a live session."}
		}
		return wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "FAKE-2 is deleted."}
	}
	err := c.dispatch(context.Background(), []string{"item", "delete", "fake-1", "fake-2"})
	if err == nil || err.Error() != "FAKE-1 has a live session." || app.count() != 2 || !strings.Contains(out.String(), "FAKE-2 is deleted.") {
		t.Errorf("%d calls, %v\n%s", app.count(), err, out)
	}
}

func TestItemOldAddress(t *testing.T) {
	const address = "https://plane.test/w/browse/OLD-7"
	for _, args := range [][]string{{"item", "show", address}, {"item", "context", address}} {
		c, _, _ := testCLI(t, "")
		app := appDaemon(t, c)
		var calls []string
		app.answer = func(call appCall) wire.AppCallResult {
			calls = append(calls, call.Action+" "+string(call.Args))
			res := wire.AppCallResult{ID: call.ID, Status: wire.AppCallOK, Summary: "ok."}
			if call.Action == "item.find" {
				res.Data = []byte(`{"key":"ABC-1"}`)
			}
			return res
		}
		if err := c.dispatch(context.Background(), args); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 2 || calls[0] != `item.find {"ref":"`+address+`"}` || !strings.HasSuffix(calls[1], `{"key":"ABC-1"}`) {
			t.Errorf("%v: %q", args, calls)
		}
	}
}

func TestItemAttachmentGet(t *testing.T) {
	c, out, _ := testCLI(t, "")
	appDaemon(t, c, webserver.Route{Pattern: "GET /v1/item-files/{id}", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "f1" || r.URL.Query().Get("key") != "FAKE-1" {
			webserver.WriteError(w, http.StatusNotFound, "This item has no file with that id.")
			return
		}
		io.WriteString(w, "bytes")
	}})
	dir := t.TempDir()
	file := filepath.Join(dir, "new", "a.txt")
	if err := c.dispatch(context.Background(), []string{"item", "attachment", "get", "fake-1", "f1", "--out", file}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "bytes" || !strings.Contains(out.String(), "(5 bytes)") {
		t.Errorf("file %q, %v\n%s", data, err, out)
	}
	err := c.dispatch(context.Background(), []string{"item", "attachment", "get", "fake-1", "none", "--out", file})
	if err == nil || !strings.Contains(err.Error(), "no file with that id") {
		t.Errorf("an unknown file: %v", err)
	}
	// A failed download keeps the file and leaves no temporary file.
	left, err := os.ReadDir(filepath.Dir(file))
	if err != nil || len(left) != 1 {
		t.Errorf("files = %v, %v", left, err)
	}
}
