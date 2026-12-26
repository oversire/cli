package main

import (
	"context"
	"encoding/json"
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
	coverRoute("GET /v1/item-images/{id}", "item image")
	coverRoute("PUT /v1/item-files/{sha256}", "item attach")
	coverRoute("GET /v1/ci/digest", "ci digest")
}

func TestItemPageActions(t *testing.T) {
	for _, tc := range []struct {
		args         []string
		data         string
		action, sent string
		want         string // part of the output
	}{
		{[]string{"item", "draft", "--title", "window sticks", "--project", "fake"}, `{"title":"Fix the window","project":"FAKE","reason":"r"}`,
			"item.draft", `{"mode":"draft","project":"FAKE","title":"window sticks"}`, "project  FAKE  r"},
		{[]string{"item", "draft", "--tidy", "--body-file", "-", "--key", "fake-1"}, `{"body":"Clean notes."}`,
			"item.draft", `{"body":"notes","key":"FAKE-1","mode":"tidy"}`, "Clean notes."},
		{[]string{"item", "show", "fake-1", "--full"}, `{"key":"FAKE-1"}`, "item.get", `{"full":true,"key":"FAKE-1"}`, `"key": "FAKE-1"`},
		{[]string{"item", "list", "--updated-since", "2026-12-01"}, `{"items":[],"total":0}`,
			"item.list", `{"updatedSince":"2026-12-01"}`, "done"},
		{[]string{"project", "ls"}, `{"projects":[{"identifier":"FAKE","name":"Fake project","open":2}]}`,
			"project.list", `{}`, "FAKE  2"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			c, out, _ := testCLI(t, "notes")
			app := appDaemon(t, c)
			answerWith(app, wire.AppCallOK, "done", tc.data)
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

func TestItemImageAndDigest(t *testing.T) {
	c, out, _ := testCLI(t, "")
	var got []string
	appDaemon(t, c,
		webserver.Route{Pattern: "GET /v1/item-images/{id}", Access: webserver.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.URL.Path+"?"+r.URL.RawQuery)
			if r.PathValue("id") == "none" {
				webserver.WriteError(w, http.StatusNotFound, "This item has no picture with that id.")
				return
			}
			w.Header().Set("Content-Type", "image/png")
			io.WriteString(w, "PNG")
		}},
		webserver.Route{Pattern: "GET /v1/ci/digest", Access: webserver.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			json.NewEncoder(w).Encode(wire.CIDigest{Day: "2026-12-24", Facts: []string{"2 runs."}, Summary: "All passed."})
		}})
	file := filepath.Join(t.TempDir(), "a.png")
	for _, args := range [][]string{
		{"item", "image", "fake-1", "a1", "--out", file},
		{"item", "image", "a1", "--intake", "in-1", "--project", "FAKE", "--out", file},
		{"ci", "digest"},
	} {
		if err := c.dispatch(context.Background(), args); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "PNG" {
		t.Errorf("file %q %v", data, err)
	}
	if strings.Join(got, " ") != "/v1/item-images/a1?key=FAKE-1 /v1/item-images/a1?intake=in-1&project=FAKE" {
		t.Errorf("calls %v", got)
	}
	if !strings.Contains(out.String(), "Digest of 2026-12-24\nAll passed.\n\n2 runs.\n") {
		t.Errorf("output %s", out)
	}
	if err := c.dispatch(context.Background(), []string{"item", "image", "FAKE-1", "none", "--out", file}); err == nil || !strings.Contains(err.Error(), "no picture") {
		t.Errorf("err %v", err)
	}
	for _, args := range [][]string{{"item", "image", "FAKE-1", "a1"}, {"item", "draft"}, {"ci", "digest", "x"}} {
		if err := c.dispatch(context.Background(), args); exitCode(err) != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
}
