// Package openin shows a folder of the daemon in the file manager or in a terminal of this machine
// (OVERSIRE-1323). A client names a thing of OverSire, never a program or a free path.
package openin

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Runner runs a program of this machine.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error)
}

// Folders are the folders that the daemon can show.
type Folders struct {
	Machine  string // this machine
	GOOS     string
	Run      Runner
	Bindings func() []wire.WorktreeBinding // the worktree of each item
	Session  func(ctx context.Context, id string) (wire.DaemonSession, bool)
	Drafts   string // the folder of the drafts of the artifacts
	Logs     string
}

func (f Folders) other(machine string) error {
	if machine == "" || strings.EqualFold(machine, f.Machine) {
		return nil
	}
	return server.Refuse(server.Conflict, "The folder is on %s.", machine)
}

// dir gives the folder that the request names.
func (f Folders) dir(ctx context.Context, q wire.OpenInRequest) (string, error) {
	switch {
	case q.Key != "":
		var other string
		for _, b := range f.Bindings() {
			if strings.EqualFold(b.Key, q.Key) {
				if f.other(b.Machine) == nil {
					return b.Dir(), nil
				}
				other = b.Machine
			}
		}
		if other != "" {
			return "", f.other(other)
		}
		return "", server.Refuse(server.NotFound, "%s has no worktree.", q.Key)
	case q.Session != "":
		s, ok := f.Session(ctx, q.Session)
		if !ok || s.Cwd == "" {
			return "", server.Refuse(server.NotFound, "There is no folder of the session %s.", q.Session)
		}
		return s.Cwd, f.other(s.Machine)
	case q.Artifact != "":
		if !filepath.IsLocal(q.Artifact) || filepath.Base(q.Artifact) != q.Artifact || q.Artifact == "." {
			return "", server.Refuse(server.Invalid, "%q is not an artifact id.", q.Artifact)
		}
		return filepath.Join(f.Drafts, q.Artifact), nil
	}
	return f.Logs, nil
}

// path gives the file or the folder to show. file must stay in dir, also after its links.
func path(dir, file string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", server.Refuse(server.NotFound, "The folder %s is not there.", dir)
	}
	if file == "" {
		return root, nil
	}
	if !filepath.IsLocal(file) || slices.Contains(strings.Split(filepath.ToSlash(file), "/"), "..") {
		return "", server.Refuse(server.Invalid, "The file must be a path in the folder.")
	}
	to, err := filepath.EvalSymlinks(filepath.Join(root, file))
	if err != nil {
		return "", server.Refuse(server.NotFound, "The file %s is not there.", file)
	}
	if rel, err := filepath.Rel(root, to); err != nil || !filepath.IsLocal(rel) {
		return "", server.Refuse(server.Invalid, "The file must be a path in the folder.")
	}
	return to, nil
}

// Open shows the folder of the request.
func (f Folders) Open(ctx context.Context, q wire.OpenInRequest) error {
	named := 0
	for _, set := range []bool{q.Key != "", q.Session != "", q.Artifact != "", q.Logs} {
		if set {
			named++
		}
	}
	if named != 1 || q.In != "finder" && q.In != "terminal" {
		return server.Refuse(server.Invalid, "Name finder or terminal, and one of key, session, artifact and logs.")
	}
	dir, err := f.dir(ctx, q)
	if err != nil {
		return err
	}
	to, err := path(dir, q.File)
	if err != nil {
		return err
	}
	info, err := os.Stat(to)
	if err != nil {
		return err
	}
	var exe string
	var args []string
	switch {
	case f.GOOS == "darwin" && q.In == "finder":
		exe, args = "open", []string{"-R", to}
	case f.GOOS == "darwin" && info.IsDir():
		exe, args = "open", []string{"-a", "Terminal", to}
	case f.GOOS == "darwin":
		return server.Refuse(server.Invalid, "A terminal opens a folder, not a file.")
	case f.GOOS == "linux" && q.In == "finder":
		if !info.IsDir() {
			to = filepath.Dir(to)
		}
		exe, args = "xdg-open", []string{to}
	default:
		return server.Refuse(server.Conflict, "This machine cannot open it in a %s.", q.In)
	}
	if _, stderr, err := f.Run.Run(ctx, exe, args, nil); err != nil {
		return server.Refuse(server.Unavailable, "%s did not open the folder: %s", exe, strings.TrimSpace(string(stderr)+" "+err.Error()))
	}
	return nil
}

// Routes gives POST /v1/open-in, for a caller on this machine only.
func (f Folders) Routes() []server.Route {
	return []server.Route{{Pattern: "POST /v1/open-in", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
		// LoopbackOnly also lets in a paired CLI and a browser with full access. They are on other machines.
		if c, _ := server.CallerFrom(r.Context()); !c.Loopback {
			server.WriteError(w, http.StatusForbidden, "Only a program on this machine opens a folder.")
			return
		}
		var q wire.OpenInRequest
		if !server.Decode(w, r, 16<<10, "", &q) {
			return
		}
		if err := f.Open(r.Context(), q); err != nil {
			server.Fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}}}
}
