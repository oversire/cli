package launch

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/wire"
)

func (d *Desk) options(ctx context.Context, _ action.Call) (action.Answer, error) {
	projects, err := d.o.Board.Projects()
	if err != nil {
		return action.Answer{}, err
	}
	added, err := d.o.Agents.List()
	if err != nil {
		return action.Answer{}, err
	}
	set := d.o.Settings.Now()
	out := wire.SessionOptions{Projects: []wire.SessionProject{}, Machines: []wire.SessionMachine{}, Machine: d.Machine(),
		Intake: set.Projects.Capture.Session.Intake, MaxBytes: set.Projects.Capture.Session.MaxBytes}
	// The built-in CLIs, then the added agents and the default agents.
	for _, h := range agentwire.Harnesses() {
		if h != agentwire.Fake && h != agentwire.Native && h != agentwire.OpenCode2 {
			out.Agents = append(out.Agents, string(h))
		}
	}
	add := func(name string) {
		if name != "" && !slices.Contains(out.Agents, name) {
			out.Agents = append(out.Agents, name)
		}
	}
	for _, a := range added {
		add(a.Def.Name)
	}
	for _, p := range projects {
		id := p.Summary.Identifier
		agent := cmp.Or(set.Project(id).Agent, set.Projects.Runtime.Agent)
		add(agent)
		out.Projects = append(out.Projects, wire.SessionProject{Key: id, Name: p.Summary.Title, Folder: SavedRoot(set, p.ProjectSnapshot),
			Agent: agent, Intake: p.Intake != nil})
	}
	for _, m := range d.All(ctx) {
		out.Machines = append(out.Machines, wire.SessionMachine{ID: m.Machine, Name: m.Machine, Online: !m.Offline})
	}
	return action.Answer{Summary: fmt.Sprintf("Projects: %d. Machines: %d.", len(out.Projects), len(out.Machines)), Data: out}, nil
}
