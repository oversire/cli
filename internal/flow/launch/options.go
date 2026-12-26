package launch

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/core/app"
)

func (d *Desk) options(ctx context.Context, _ app.Call) (app.Answer, error) {
	projects, err := d.o.Board.Projects()
	if err != nil {
		return app.Answer{}, err
	}
	added, err := d.o.Agents.List()
	if err != nil {
		return app.Answer{}, err
	}
	set := d.o.Settings.Now()
	out := SessionOptions{Projects: []SessionProject{}, Machines: []SessionMachine{}, Machine: d.Machine(),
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
		out.Projects = append(out.Projects, SessionProject{Key: id, Name: p.Summary.Title, Folder: SavedRoot(set, p.ProjectSnapshot),
			Agent: agent, Intake: p.Intake != nil})
	}
	for _, m := range d.All(ctx) {
		out.Machines = append(out.Machines, SessionMachine{ID: m.Machine, Name: m.Machine, Online: !m.Offline})
	}
	return app.Answer{Summary: fmt.Sprintf("Projects: %d. Machines: %d.", len(out.Projects), len(out.Machines)), Data: out}, nil
}
