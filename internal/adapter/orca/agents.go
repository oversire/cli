package orca

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// The agent kinds and the models of Orca change seldom, so each list stays 10 minutes. A fetch of the
// models waits for the provider to list them: some providers start a temporary session.
const (
	agentsTTL  = 10 * time.Minute
	agentsWait = 20 * time.Second
	modelsWait = 60 * time.Second
)

// Agents gives the agent kinds that Orca detects on this host: `orca agent installed`.
func (o *Orca) Agents(ctx context.Context) ([]session.RuntimeAgent, error) {
	return o.agents.Get(ctx, ID, o.installedAgents)
}

func (o *Orca) installedAgents(ctx context.Context) ([]session.RuntimeAgent, error) {
	var r struct {
		Agents []session.RuntimeAgent `json:"agents"`
	}
	if err := o.callInto(ctx, agentsWait, &r, "agent", "installed"); err != nil {
		return nil, err
	}
	out := []session.RuntimeAgent{}
	for _, a := range r.Agents {
		if a.ID != "" {
			a.Name = cmp.Or(a.Name, a.ID)
			out = append(out, a)
		}
	}
	return out, nil
}

// AgentModels gives the models that Orca lists for the agent kind, in the main workspace of repo. With no
// repo, or when Orca has no main workspace there, Orca lists the models of the host. An agent kind that
// Orca does not list gives ErrNotFound.
func (o *Orca) AgentModels(ctx context.Context, agent, repo string) (agentdef.AgentModels, error) {
	key := agent + "\n" + repo
	return o.models.Get(ctx, key, func(ctx context.Context) (agentdef.AgentModels, error) { return o.orcaModels(ctx, agent, repo) })
}

func (o *Orca) orcaModels(ctx context.Context, agent, repo string) (agentdef.AgentModels, error) {
	out := agentdef.AgentModels{Agent: agent, Models: []agentdef.AgentModel{}, Source: agentdef.ModelSourceOrca}
	installed, err := o.Agents(ctx)
	if err != nil {
		return out, err
	}
	if !slices.ContainsFunc(installed, func(a session.RuntimeAgent) bool { return a.ID == agent }) {
		return out, fmt.Errorf("%w: Orca does not list the agent %s", runtime.ErrNotFound, agent)
	}
	args := []string{"agent", "models", "--agent", agent}
	if repo != "" {
		if main, err := o.mainWorkspace(ctx, repo); err == nil {
			args = append(args, "--worktree", "id:"+main)
		} else {
			o.log.InfoContext(ctx, "orca: the models of the host, not of the workspace", "repo", repo, "err", err)
		}
	}
	var r struct {
		Models []struct {
			ID          string `json:"id"`
			Label       string `json:"label"`
			Description string `json:"description"`
			IsDefault   bool   `json:"isDefault"`
			Efforts     []struct {
				Value string `json:"value"`
			} `json:"efforts"`
		} `json:"models"`
	}
	if err := o.callInto(ctx, modelsWait, &r, args...); err != nil {
		var e *Error
		if errors.As(err, &e) && e.Code == "agent_unconfigured" {
			return out, fmt.Errorf("%w: Orca does not list the agent %s", runtime.ErrNotFound, agent)
		}
		return out, err
	}
	for _, m := range r.Models {
		if m.ID == "" {
			continue
		}
		mm := agentdef.AgentModel{ID: m.ID, Name: m.Label, Description: m.Description, IsDefault: m.IsDefault}
		for _, e := range m.Efforts {
			if e.Value != "" {
				mm.Efforts = append(mm.Efforts, e.Value)
			}
		}
		out.Models = append(out.Models, mm)
	}
	if len(out.Models) == 0 {
		out.Source, out.Reason = agentdef.ModelSourceNone, "Orca lists no model for "+agent+"."
	}
	return out, nil
}
