// Package openin shows a folder of the daemon in the file manager or in a terminal of this machine
// (OVERSIRE-1323). A client names a thing of OverSire, never a program or a free path.
package openin

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
)

// Go-only: OpenInRequest is the body of POST /v1/open-in. One of Key, Session, Artifact and Logs names the folder.
//
//contract:open-in
type OpenInRequest struct {
	In string `json:"in" contract:"enum=finder|terminal"` // finder or terminal
	// An item key: its worktree.
	Key string `json:"key,omitempty"`
	// A session id: its folder.
	Session string `json:"session,omitempty"`
	// An artifact id: its draft folder.
	Artifact string `json:"artifact,omitempty"`
	// The log folder of the daemon.
	Logs bool `json:"logs,omitempty"`
	// A relative path in the folder.
	File string `json:"file,omitempty"`
}

// Runner runs a program of this machine.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error)
}

// Folders are the folders that the daemon can show.
type Folders struct {
	Machine  string // this machine
	GOOS     string
	Run      Runner
	Bindings func() []binding.WorktreeBinding // the worktree of each item
	Session  func(ctx context.Context, id string) (session.DaemonSession, bool)
	Drafts   string // the folder of the drafts of the artifacts
	Logs     string
}

func (f Folders) other(machine string) error {
	if machine == "" || strings.EqualFold(machine, f.Machine) {
		return nil
	}
	return app.Refuse(app.Conflict, "The folder is on %s.", machine)
}

// dir gives the folder that the request names.
func (f Folders) dir(ctx context.Context, q OpenInRequest) (string, error) {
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
		return "", app.Refuse(app.NotFound, "%s has no worktree.", q.Key)
	case q.Session != "":
		s, ok := f.Session(ctx, q.Session)
		if !ok || s.Cwd == "" {
			return "", app.Refuse(app.NotFound, "There is no folder of the session %s.", q.Session)
		}
		return s.Cwd, f.other(s.Machine)
	case q.Artifact != "":
		if !filepath.IsLocal(q.Artifact) || filepath.Base(q.Artifact) != q.Artifact || q.Artifact == "." {
			return "", app.Refuse(app.Invalid, "%q is not an artifact id.", q.Artifact)
		}
		return filepath.Join(f.Drafts, q.Artifact), nil
	}
	return f.Logs, nil
}

// path gives the file or the folder to show. file must stay in dir, also after its links.
func path(dir, file string) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", app.Refuse(app.NotFound, "The folder %s is not there.", dir)
	}
	if file == "" {
		return root, nil
	}
	if !filepath.IsLocal(file) || slices.Contains(strings.Split(filepath.ToSlash(file), "/"), "..") {
		return "", app.Refuse(app.Invalid, "The file must be a path in the folder.")
	}
	to, err := filepath.EvalSymlinks(filepath.Join(root, file))
	if err != nil {
		return "", app.Refuse(app.NotFound, "The file %s is not there.", file)
	}
	if rel, err := filepath.Rel(root, to); err != nil || !filepath.IsLocal(rel) {
		return "", app.Refuse(app.Invalid, "The file must be a path in the folder.")
	}
	return to, nil
}

// command gives the program that shows to in finder or terminal on this system.
func (f Folders) command(in, to string, isDir bool) (string, []string, error) {
	switch {
	case f.GOOS == "darwin" && in == "finder":
		return "open", []string{"-R", to}, nil
	case f.GOOS == "darwin" && isDir:
		return "open", []string{"-a", "Terminal", to}, nil
	case f.GOOS == "darwin":
		return "", nil, app.Refuse(app.Invalid, "A terminal opens a folder, not a file.")
	case f.GOOS == "linux" && in == "finder":
		if !isDir {
			to = filepath.Dir(to)
		}
		return "xdg-open", []string{to}, nil
	}
	return "", nil, app.Refuse(app.Conflict, "This machine cannot open it in a %s.", in)
}

// Open shows the folder of the request.
func (f Folders) Open(ctx context.Context, q OpenInRequest) error {
	named := 0
	for _, set := range []bool{q.Key != "", q.Session != "", q.Artifact != "", q.Logs} {
		if set {
			named++
		}
	}
	if named != 1 || q.In != "finder" && q.In != "terminal" {
		return app.Refuse(app.Invalid, "Name finder or terminal, and one of key, session, artifact and logs.")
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
	exe, args, err := f.command(q.In, to, info.IsDir())
	if err != nil {
		return err
	}
	if _, stderr, err := f.Run.Run(ctx, exe, args, nil); err != nil {
		return app.Refuse(app.Unavailable, "%s did not open the folder: %s", exe, strings.TrimSpace(string(stderr)+" "+err.Error()))
	}
	return nil
}
