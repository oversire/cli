package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/code/openin"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
)

type openRunner struct{ calls [][]string }

func (r *openRunner) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	r.calls = append(r.calls, append([]string{exe}, args...))
	return nil, nil, nil
}

func TestOpenIn(t *testing.T) {
	// The temporary folder of a Mac is behind a link.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree, cwd, drafts, logs := filepath.Join(root, "tree"), filepath.Join(root, "session"), filepath.Join(root, "drafts"), filepath.Join(root, "logs")
	for _, dir := range []string{tree, cwd, filepath.Join(drafts, "art-1"), logs} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(tree, "a.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(tree, "out")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		by   server.Caller
		goos string
		req  openin.OpenInRequest
		code int
		want []string
	}{
		{name: "worktree", req: openin.OpenInRequest{In: "finder", Key: "a-1"}, code: 204, want: []string{"open", "-R", tree}},
		{name: "file", req: openin.OpenInRequest{In: "finder", Key: "A-1", File: "a.go"}, code: 204, want: []string{"open", "-R", filepath.Join(tree, "a.go")}},
		{name: "session", req: openin.OpenInRequest{In: "terminal", Session: "s-1"}, code: 204, want: []string{"open", "-a", "Terminal", cwd}},
		{name: "artifact", req: openin.OpenInRequest{In: "finder", Artifact: "art-1"}, code: 204, want: []string{"open", "-R", filepath.Join(drafts, "art-1")}},
		{name: "logs on Linux", goos: "linux", req: openin.OpenInRequest{In: "finder", Logs: true}, code: 204, want: []string{"xdg-open", logs}},
		{name: "a terminal on Linux", goos: "linux", req: openin.OpenInRequest{In: "terminal", Logs: true}, code: 409},
		{name: "a terminal on a file", req: openin.OpenInRequest{In: "terminal", Key: "A-1", File: "a.go"}, code: 400},
		{name: "dot dot", req: openin.OpenInRequest{In: "finder", Key: "A-1", File: "x/../../session"}, code: 400},
		{name: "absolute", req: openin.OpenInRequest{In: "finder", Key: "A-1", File: "/etc"}, code: 400},
		{name: "a link out", req: openin.OpenInRequest{In: "finder", Key: "A-1", File: "out/session"}, code: 400},
		{name: "artifact path", req: openin.OpenInRequest{In: "finder", Artifact: "../logs"}, code: 400},
		{name: "two folders", req: openin.OpenInRequest{In: "finder", Key: "A-1", Logs: true}, code: 400},
		{name: "a program of the client", req: openin.OpenInRequest{In: "sh", Logs: true}, code: 400},
		{name: "another machine", req: openin.OpenInRequest{In: "finder", Key: "A-2"}, code: 409},
		{name: "no worktree", req: openin.OpenInRequest{In: "finder", Key: "A-3"}, code: 404},
		{name: "a remote browser", by: server.Caller{Kind: string(fleet.DeviceWeb), Access: fleet.WebFull}, req: openin.OpenInRequest{In: "finder", Logs: true}, code: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := &openRunner{}
			folders := openin.Folders{Machine: "mbp", GOOS: "darwin", Run: run, Drafts: drafts, Logs: logs,
				Bindings: func() []binding.WorktreeBinding {
					return []binding.WorktreeBinding{{Key: "A-1", Machine: "mbp", Root: root, Group: "tree"}, {Key: "A-2", Machine: "mini", Group: "/x"}}
				},
				Session: func(_ context.Context, id string) (session.DaemonSession, bool) {
					return session.DaemonSession{ID: id, Cwd: cwd, Machine: "mbp"}, true
				}}
			if tc.goos != "" {
				folders.GOOS = tc.goos
			}
			by := loopback
			if tc.by != (server.Caller{}) {
				by = tc.by
			}
			body, _ := json.Marshal(tc.req)
			w := callRoutes(server.NewOpenRoutes(folders).Routes(), by, http.MethodPost, "/v1/open-in", string(body))
			var got []string
			if len(run.calls) > 0 {
				got = run.calls[0]
			}
			if w.Code != tc.code || !slices.Equal(got, tc.want) {
				t.Fatalf("%d %s %q", w.Code, w.Body, run.calls)
			}
		})
	}
}
