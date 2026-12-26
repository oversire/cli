package orca

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// Probe reads `orca status`. An error of the CLI makes the runtime not reachable.
func (o *Orca) Probe(ctx context.Context) session.DaemonRuntime {
	d := session.DaemonRuntime{ID: ID, Name: "Orca", Installed: o.installed()}
	if !d.Installed {
		d.Error = "The Orca CLI is not at " + o.exe + "."
		return d
	}
	var st struct {
		Runtime struct {
			Reachable  bool   `json:"reachable"`
			AppVersion string `json:"appVersion"`
		} `json:"runtime"`
	}
	if err := o.callInto(ctx, 10*time.Second, &st, "status"); err != nil {
		d.Error = err.Error()
		return d
	}
	d.Reachable, d.Version = st.Runtime.Reachable, st.Runtime.AppVersion
	if !d.Reachable {
		d.Error = "Orca is not running."
	}
	return d
}

func (o *Orca) installed() bool {
	if filepath.IsAbs(o.exe) {
		_, err := o.stat(o.exe)
		return err == nil
	}
	return true
}

func (o *Orca) Repos(ctx context.Context) ([]session.DaemonRepo, error) {
	var r struct {
		Repos []struct {
			ID          string `json:"id"`
			Path        string `json:"path"`
			DisplayName string `json:"displayName"`
			Kind        string `json:"kind"`
		} `json:"repos"`
	}
	if err := o.callInto(ctx, 20*time.Second, &r, "repo", "list"); err != nil {
		return nil, err
	}
	out := []session.DaemonRepo{}
	for _, d := range r.Repos {
		if d.ID == "" || d.Path == "" {
			continue
		}
		name := d.DisplayName
		if name == "" {
			name = filepath.Base(d.Path)
		}
		out = append(out, session.DaemonRepo{ID: d.ID, Runtime: ID, Name: name, Path: d.Path, Folder: d.Kind == "folder"})
	}
	return out, nil
}

// worktree is one row of `worktree ps`.
type worktree struct {
	ID           string `json:"worktreeId"`
	Repo         string `json:"repo"`
	Path         string `json:"path"`
	DisplayName  string `json:"displayName"`
	Comment      string `json:"comment"`
	Branch       string `json:"branch"`
	IsArchived   bool   `json:"isArchived"`
	IsMain       bool   `json:"isMainWorktree"`
	LiveTerms    int    `json:"liveTerminalCount"`
	LastActivity int64  `json:"lastActivityAt"` // ms
}

func (w worktree) kind() session.WorkspaceKind {
	switch {
	case w.IsMain:
		return session.KindMain
	case strings.Contains(w.ID, "::workspace:"):
		return session.KindFolder
	}
	return session.KindWorktree
}

func (o *Orca) worktrees(ctx context.Context) ([]worktree, error) {
	var ps struct {
		Worktrees []worktree `json:"worktrees"`
	}
	if err := o.callInto(ctx, 20*time.Second, &ps, "worktree", "ps", "--limit", "500"); err != nil {
		return nil, err
	}
	return ps.Worktrees, nil
}

// Workspaces gives the cards that are not archived, each with its terminals. It uses the shared read
// when no command changed Orca after it, else it reads Orca.
func (o *Orca) Workspaces(ctx context.Context) ([]session.DaemonWorkspace, error) {
	terms := map[string][]session.DaemonTerminal{}
	add := func(worktree, handle, title, pane string, orphaned bool) {
		if handle != "" {
			terms[worktree] = append(terms[worktree], session.DaemonTerminal{ID: handle, Title: title, Session: pane, Orphaned: orphaned})
		}
	}
	if s, ok := o.gate.Last(); ok && !s.Dirty && len(s.Terminals) < gateLimit {
		for _, t := range s.Terminals {
			add(t.WorktreeID, t.Handle, t.Title, t.PaneKey(), t.Orphaned)
		}
		return workspaceCards(s.rows, terms), nil
	}
	wts, err := o.worktrees(ctx)
	if err != nil {
		return nil, err
	}
	var list struct {
		Terminals []terminal `json:"terminals"`
	}
	if err := o.callInto(ctx, 20*time.Second, &list, "terminal", "list", "--limit", "1000"); err != nil {
		return nil, err
	}
	for _, t := range list.Terminals {
		add(t.Worktree, t.Handle, t.Title, t.paneKey(), t.Orphaned)
	}
	return workspaceCards(wts, terms), nil
}

// workspaceCards makes the cards of the workspaces that are not archived. terms holds the terminals of each workspace.
func workspaceCards(wts []worktree, terms map[string][]session.DaemonTerminal) []session.DaemonWorkspace {
	out := []session.DaemonWorkspace{}
	for _, w := range wts {
		if w.ID == "" || w.IsArchived {
			continue
		}
		out = append(out, session.DaemonWorkspace{
			ID: w.ID, Runtime: ID, Repo: w.Repo, Path: w.Path, Name: w.DisplayName, Comment: w.Comment, Kind: w.kind(),
			Branch: strings.TrimPrefix(w.Branch, "refs/heads/"), LiveTerminals: w.LiveTerms,
			LastActivity: time.UnixMilli(w.LastActivity).UTC(), Terminals: terms[w.ID],
		})
	}
	return out
}

// RemoveWorkspace runs `orca worktree rm`. Orca stops the terminals. A folder card closes, and the folder stays.
func (o *Orca) RemoveWorkspace(ctx context.Context, id string, force, runHooks bool) (session.WorkspaceRemoval, error) {
	var none session.WorkspaceRemoval
	wts, err := o.worktrees(ctx)
	if err != nil {
		return none, err
	}
	var found *worktree
	for i := range wts {
		if wts[i].ID == id && !wts[i].IsArchived {
			found = &wts[i]
		}
	}
	if found == nil {
		return none, fmt.Errorf("%w: Orca has no workspace %s", runtime.ErrNotFound, id)
	}
	if found.IsMain {
		return none, errors.New("OverSire does not remove the main checkout of a repo.") //nolint:staticcheck // a person reads the text
	}
	args := []string{"worktree", "rm", "--worktree", "id:" + id}
	if force {
		args = append(args, "--force")
	}
	if runHooks {
		args = append(args, "--run-hooks")
	}
	var r struct {
		Warning  string   `json:"warning"`
		Warnings []string `json:"warnings"`
	}
	if err := o.callInto(ctx, 120*time.Second, &r, args...); err != nil {
		return none, err
	}
	if r.Warning != "" {
		r.Warnings = append(r.Warnings, r.Warning)
	}
	return session.WorkspaceRemoval{Warning: strings.Join(r.Warnings, " ")}, nil
}

// Reveal brings the terminal to the front of the Orca window, then shows Orca.
func (o *Orca) Reveal(ctx context.Context, s session.SessionRef) error {
	if _, err := o.call(ctx, 20*time.Second, "terminal", "switch", "--terminal", s.ID); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, stderr, err := o.run.Run(ctx, "/usr/bin/open", []string{"-a", "Orca"}, nil)
	if err != nil {
		return fmt.Errorf("open Orca: %s", strings.TrimSpace(string(stderr)+" "+err.Error()))
	}
	return nil
}
