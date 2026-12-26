//go:build !windows

package visor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	agentvisor "github.com/trebi-ai/agent-visor"
	"github.com/trebi-ai/agent-visor/workdir"

	"github.com/oversire/cli/internal/session"
)

// Repos gives the projects of the visor.
func (rt *Runtime) Repos(ctx context.Context) ([]session.DaemonRepo, error) {
	ps, err := rt.host.Projects(ctx, agentvisor.Filter{})
	if err != nil {
		return nil, err
	}
	out := []session.DaemonRepo{}
	for _, p := range ps {
		out = append(out, session.DaemonRepo{ID: p.ID, Runtime: ID, Name: p.Name, Path: p.Path, Folder: !p.Git})
	}
	return out, nil
}

// Workspaces gives the active workdirs of the visor, each with its OverSire sessions as terminals.
func (rt *Runtime) Workspaces(ctx context.Context) ([]session.DaemonWorkspace, error) {
	wds, err := rt.host.Workdirs(ctx, agentvisor.Filter{})
	if err != nil {
		return nil, err
	}
	ps, err := rt.host.Projects(ctx, agentvisor.Filter{})
	if err != nil {
		return nil, err
	}
	projects := map[string]agentvisor.Project{}
	for _, p := range ps {
		projects[p.ID] = p
	}
	vss, err := rt.host.Sessions(ctx, agentvisor.Filter{Labels: map[string]string{LabelRuntime: ID}})
	if err != nil {
		return nil, err
	}
	out := []session.DaemonWorkspace{}
	for _, w := range wds {
		if w.State != agentvisor.WorkdirActive {
			continue
		}
		ws := session.DaemonWorkspace{
			ID: workspaceID(projects[w.Project], w), Runtime: ID, Repo: w.Project, Path: w.Path, Name: w.Key,
			Kind: session.WorkspaceKind(w.Kind), Branch: w.Branch, LastActivity: w.UpdatedAt,
		}
		for _, vs := range vss {
			if vs.Workdir != w.ID {
				continue
			}
			if vs.State.Live() {
				ws.LiveTerminals++
			}
			if vs.UpdatedAt.After(ws.LastActivity) {
				ws.LastActivity = vs.UpdatedAt
			}
			id := vs.Labels[LabelSession]
			ws.Terminals = append(ws.Terminals, session.DaemonTerminal{ID: id, Title: vs.Title, Session: id, Orphaned: vs.State == agentvisor.StateLost})
		}
		out = append(out, ws)
	}
	return out, nil
}

// workspaceID is "<repo name>/<key>", the workspace id of the sessions. A workdir with no key has its visor id.
func workspaceID(p agentvisor.Project, w agentvisor.Workdir) string {
	if w.Key == "" || p.Path == "" {
		return w.ID
	}
	return filepath.Base(p.Path) + "/" + w.Key
}

// RemoveWorkspace stops the sessions of the workdir and removes it. The visor runs the teardown script
// of the repository, so runHooks has no effect.
func (rt *Runtime) RemoveWorkspace(ctx context.Context, id string, force, _ bool) (session.WorkspaceRemoval, error) {
	var none session.WorkspaceRemoval
	wds, err := rt.host.Workdirs(ctx, agentvisor.Filter{})
	if err != nil {
		return none, err
	}
	ps, err := rt.host.Projects(ctx, agentvisor.Filter{})
	if err != nil {
		return none, err
	}
	projects := map[string]agentvisor.Project{}
	for _, p := range ps {
		projects[p.ID] = p
	}
	var found *agentvisor.Workdir
	for i, w := range wds {
		if w.ID == id || workspaceID(projects[w.Project], w) == id {
			found = &wds[i]
			break
		}
	}
	if found == nil {
		return none, fmt.Errorf("The oversire runtime has no workspace %s.", id) //nolint:staticcheck // a person reads the text
	}
	if found.Kind != agentvisor.WorkdirWorktree {
		return none, fmt.Errorf("The workspace %s is not a worktree. Remove only a worktree.", id) //nolint:staticcheck // a person reads the text
	}
	if err := rt.stopSessions(ctx, found.ID); err != nil {
		return none, err
	}
	if err := rt.host.RemoveWorkdir(ctx, found.ID, force); err != nil {
		if errors.Is(err, workdir.ErrDirty) {
			return none, fmt.Errorf("The worktree %s has changes. Remove it with force to delete them.", found.Path) //nolint:staticcheck // a person reads the text
		}
		return none, err
	}
	return none, nil
}

// stopSessions stops each live session of a workdir.
func (rt *Runtime) stopSessions(ctx context.Context, workdirID string) error {
	vss, err := rt.host.Sessions(ctx, agentvisor.Filter{Workdir: workdirID})
	if err != nil {
		return err
	}
	for _, vs := range vss {
		if vs.State == agentvisor.StateExited {
			continue
		}
		var stopErr error
		if s, err := rt.session(session.SessionRef{ID: vs.Labels[LabelSession]}); err == nil {
			stopErr = s.stop(ctx)
		} else {
			stopErr = rt.host.Stop(ctx, vs.ID)
		}
		if stopErr != nil {
			return stopErr
		}
	}
	return nil
}
