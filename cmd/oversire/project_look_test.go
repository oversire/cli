package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/icon"
	"github.com/oversire/cli/provider"
)

func TestProjectLookAndIcon(t *testing.T) {
	c, out, _ := testCLI(t, "")
	dir := t.TempDir()
	book := icon.NewBook(icon.Options{Data: dir, Changed: func() {}, Log: slog.New(slog.DiscardHandler),
		Projects: func() []provider.Project { return []provider.Project{{Identifier: "ACME"}} },
		Settings: func() settings.Settings { return settings.Settings{} }})
	appDaemon(t, c, webserver.NewIconRoutes(book).Routes(func(h http.HandlerFunc) http.HandlerFunc { return h })...)
	var img bytes.Buffer
	_ = png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	in, got := filepath.Join(dir, "in.png"), filepath.Join(dir, "out.png")
	text := filepath.Join(dir, "in.txt")
	for path, body := range map[string][]byte{in: img.Bytes(), text: []byte("<svg/>")} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.dispatch(context.Background(), append([]string{"project"}, args...)); err != nil {
			t.Fatal(args, err)
		}
		return strings.Join(strings.Fields(out.String()), " ")
	}
	if s := run("look"); !strings.HasSuffix(s, "ACME letter - off off") {
		t.Fatal(s)
	}
	run("icon", "acme", "--set", in)
	if s := run("look", "acme"); !strings.HasSuffix(s, "ACME image - off off") {
		t.Fatal(s)
	}
	run("icon", "ACME", "--out", got)
	if raw, err := os.ReadFile(got); err != nil || !bytes.HasPrefix(raw, []byte("\x89PNG")) {
		t.Fatal(err)
	}
	run("icon", "--project", "ACME", "--clear")
	if s := run("look", "--json"); !strings.Contains(s, `"mark": "letter"`) {
		t.Fatal(s)
	}
	for _, bad := range [][]string{{"icon", "ACME"}, {"icon", "ACME", "--clear", "--out", got}, {"icon", "ACME", "--set", text},
		{"look", "ACME", "--hidden", "yes"}, {"look", "--muted", "on"}, {"look", "A", "B"}} {
		if err := c.dispatch(context.Background(), append([]string{"project"}, bad...)); exitCode(err) != 2 {
			t.Error(bad, err)
		}
	}
	if err := c.dispatch(context.Background(), []string{"project", "look", "NOPE"}); exitCode(err) != 1 {
		t.Error(err)
	}
}

func TestProjectLookAndMemoryActions(t *testing.T) {
	for _, tc := range []struct {
		argv   []string
		action string // empty: a usage error
		args   string
	}{
		{[]string{"look", "acme", "--icon", "org:acme", "--color", "none", "--hidden", "on", "--muted", "off"}, "project.setLook",
			`{"color":"none","hidden":true,"icon":"org:acme","muted":false,"project":"ACME"}`},
		{[]string{"memory", "acme"}, "project.memory", `{"project":"ACME"}`},
		{[]string{"memory", "acme", "--add", "Use fakes."}, "project.setMemory", `{"project":"ACME","text":"Use fakes."}`},
		{[]string{"memory", "acme", "--edit", "fact-1", "Use real code."}, "project.setMemory", `{"id":"fact-1","project":"ACME","text":"Use real code."}`},
		{[]string{"memory", "--project", "acme", "--edit", "fact-1", "New."}, "project.setMemory", `{"id":"fact-1","project":"ACME","text":"New."}`},
		{[]string{"memory", "acme", "--rm", "fact-1"}, "project.removeMemory", `{"id":"fact-1","project":"ACME"}`},
		{argv: []string{"memory", "acme", "--add", "a", "--rm", "fact-1"}},
		{argv: []string{"memory"}},
		{argv: []string{"memory", "acme", "more"}},
	} {
		call, args, _, err := runMisc(t, ``, append([]string{"project"}, tc.argv...)...)
		if tc.action == "" {
			if exitCode(err) != 2 || call.Action != "" {
				t.Error(tc.argv, err, call.Action)
			}
		} else if err != nil || call.Action != tc.action || args != tc.args {
			t.Error(tc.argv, err, call.Action, args)
		}
	}
	_, _, out, err := runMisc(t, `{"project":"ACME","facts":[{"id":"fact-1","text":"Use fakes."}]}`, "project", "memory", "ACME")
	if err != nil || !strings.Contains(out, "fact-1  Use fakes.") {
		t.Fatal(out, err)
	}
}

func init() {
	coverRoute("GET /v1/project-looks", "project look")
	coverRoute("GET /v1/projects/{key}/icon", "project icon --out")
	coverRoute("PUT /v1/projects/{key}/icon", "project icon --set")
	coverRoute("DELETE /v1/projects/{key}/icon", "project icon --clear")
}
