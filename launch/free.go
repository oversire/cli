package launch

// A session with no item: the rules of the New session panel of the app.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxSessionTitle = 80

	defaultFilesPrompt  = "{text}\n\nAttached files:\n{paths}"
	defaultIntakePrompt = "{text}\n\nThe intake item of this session is {key}."
)

func (d *Desk) newSession(ctx context.Context, c action.Call) (action.Answer, error) {
	var in wire.NewSession
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	return d.finish(ctx, "session.new", c, func(ctx context.Context) (Started, string, error) {
		s, err := d.New(ctx, c.Who, in)
		return s, "A session", err
	})
}

// intakeItem is the item that intake.create made.
type intakeItem struct {
	Key, ID, URL string
	Intake       struct{ ID string }
}

// New starts a session with no item. It makes each check before the first change.
func (d *Desk) New(ctx context.Context, who server.Who, n wire.NewSession) (Started, error) {
	var none Started
	if list, err := d.o.Board.Projects(); err != nil {
		return none, err
	} else if len(list) == 0 || strings.TrimSpace(n.Project) == "" {
		return none, action.NotAllowed("Track a project first.")
	}
	p, err := d.o.Board.Project(strings.TrimSpace(n.Project))
	if err != nil {
		return none, err
	}
	key, set := p.Summary.Identifier, d.o.Settings.Now()
	folder := SavedRoot(set, p.ProjectSnapshot)
	if folder == "" {
		return none, action.NotAllowed("Set the folder of %s in the project settings.", key)
	}
	member, ok := d.member(cmp.Or(n.Machine, d.Machine()))
	if !ok {
		return none, action.NotAllowed("No machine %s in the group.", cmp.Or(n.Machine, d.Machine()))
	}
	text := strings.TrimSpace(n.Prompt)
	if text == "" && len(n.Files) == 0 {
		return none, action.NotAllowed("Type a prompt or attach a file.")
	}
	if n.Intake && p.Intake == nil {
		return none, action.NotAllowed("Intake is off for %s.", key)
	}
	size, err := d.uploaded(n.Files)
	if err != nil {
		return none, err
	}
	if limit := set.Projects.Capture.Session.MaxBytes; !n.Intake && size > int64(limit) {
		return none, action.NotAllowed("Files are over %d MB. Turn on intake to send them.", limit>>20)
	}

	project := set.Project(key)
	standard := cmp.Or(project.Agent, set.Projects.Runtime.Agent)
	name := cmp.Or(n.Agent, standard)
	title, terminal := sessionTitle(text), terminalName(strings.TrimPrefix(name, "orca:"), text)
	agent, err := d.agentOn(member.Machine, name, p.ProjectSnapshot, Vars{Name: terminal, Key: key, Title: title})
	if err != nil {
		return none, err
	}
	if name == standard && project.AgentModel != "" {
		agent.Model = project.AgentModel
	}

	var item intakeItem
	var note string
	prompt := text
	switch {
	case n.Intake:
		if err := d.o.Acts.Invoke(ctx, who, "intake.create", map[string]any{"project": key, "title": cmp.Or(strings.TrimSpace(n.Title), title),
			"body": text}, &item); err != nil {
			return none, err
		}
		note = d.attach(ctx, who, key, item, n.Files)
		template := cmp.Or(set.Projects.Runtime.SessionIntakePrompt, defaultIntakePrompt)
		if len(n.Files) == 0 { // the lines about the files drop
			var lines []string
			for line := range strings.SplitSeq(template, "\n") {
				if !strings.Contains(line, "{item}") {
					lines = append(lines, line)
				}
			}
			template = strings.Join(lines, "\n")
		}
		prompt = strings.TrimSpace(strings.NewReplacer("{text}", text, "{key}", item.Key, "{item}", item.ID, "{intake}", item.Intake.ID,
			"{workspace}", p.Summary.Ref.Account.ID, "{project}", key).Replace(template))
	case len(n.Files) > 0:
		paths := n.Files
		if member.Machine != d.o.Group.Self().Machine {
			if paths, err = d.copyFiles(ctx, member.Machine, n.Files); err != nil {
				return none, err
			}
		}
		prompt = strings.TrimSpace(strings.NewReplacer("{text}", text, "{paths}", strings.Join(paths, "\n")).
			Replace(cmp.Or(set.Projects.Runtime.SessionFilesPrompt, defaultFilesPrompt)))
	}

	req := wire.LaunchRequest{Repo: folder, Prompt: prompt, Title: terminal, InPlace: true}
	agent.Apply(&req)
	s, err := d.open(ctx, member.Machine, "", req)
	if err != nil {
		if item.Key != "" {
			err = fmt.Errorf("%s is in the intake, but the session did not start: %w", item.Key, err)
		}
		return none, err
	}
	s.Note = strings.TrimSpace(s.Note + " " + note)
	return s, nil
}

// InCheckout makes each check of a session in the checkout of p, and gives its start, so that a caller can make the
// item of the session between the two. The start links the session to the item key.
func (d *Desk) InCheckout(ctx context.Context, p docs.ProjectSnapshot, title string) (
	func(ctx context.Context, key, prompt string) (Started, error), error) {
	set, id := d.o.Settings.Now(), p.Summary.Identifier
	folder := SavedRoot(set, p)
	if folder == "" {
		return nil, action.NotAllowed("Set the folder of %s in the project settings.", id)
	}
	project := set.Project(id)
	agent, err := d.Agent(cmp.Or(project.Agent, set.Projects.Runtime.Agent), p,
		Vars{Name: "snap-" + strings.ToLower(id), Key: id, Title: title})
	if err != nil {
		return nil, err
	}
	agent.Model = cmp.Or(project.AgentModel, agent.Model)
	machine := d.Machine()
	var page wire.DaemonRuntimesPage
	if err := d.Call(ctx, machine, http.MethodGet, "/v1/runtimes", nil, &page); err != nil {
		return nil, err
	}
	if pick(page.Runtimes, wire.LaunchRequest{RuntimeAgent: agent.RuntimeAgent}) == "" {
		return nil, action.NotAllowed("%s has no agent runtime that runs.", machine)
	}
	return func(ctx context.Context, key, prompt string) (Started, error) {
		req := wire.LaunchRequest{Repo: folder, Prompt: prompt, Title: "snap-" + key, InPlace: true}
		agent.Apply(&req)
		return d.open(ctx, machine, key, req)
	}, nil
}

// uploaded gives the size of the files. It refuses a path that POST /v1/files did not give.
func (d *Desk) uploaded(paths []string) (int64, error) {
	var size int64
	for _, p := range paths {
		info, err := os.Lstat(p)
		if filepath.Clean(p) != p || filepath.Dir(filepath.Dir(p)) != filepath.Clean(d.o.Files) || err != nil || !info.Mode().IsRegular() {
			return 0, action.NotAllowed("%s is not an uploaded file.", p)
		}
		size += info.Size()
	}
	return size, nil
}

// attach adds the files to the intake item. A file that does not upload does not stop the start: the note names it.
func (d *Desk) attach(ctx context.Context, who server.Who, project string, item intakeItem, paths []string) string {
	var missing []string
	for _, p := range paths {
		name := filepath.Base(p)
		data, err := os.ReadFile(p)
		if err == nil {
			err = d.o.Acts.Invoke(ctx, who, "item.attach", map[string]any{"key": item.Key, "name": name, "data": data,
				"mimeType": mime.TypeByExtension(filepath.Ext(name)), "project": project, "id": item.ID, "url": item.URL}, new(any))
		}
		if err != nil {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("%d of %d files did not upload to %s: %s.", len(missing), len(paths), item.Key, strings.Join(missing, ", "))
}

// copyFiles gives the files to the daemon of machine. One call for each file keeps equal names apart.
func (d *Desk) copyFiles(ctx context.Context, machine string, paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var res wire.WorkspaceFilesResult
		body := wire.WorkspaceFiles{Files: []wire.WorkspaceFile{{Name: filepath.Base(p), Data: data}}}
		if err := d.reach(ctx, machine, sendWait, http.MethodPost, "/v1/files", body, &res); err != nil {
			return nil, fmt.Errorf("%s did not take the files: %w", machine, err)
		}
		if len(res.Paths) != 1 {
			return nil, errors.New(machine + " did not give the path of " + filepath.Base(p) + ".")
		}
		out = append(out, res.Paths[0])
	}
	return out, nil
}

// sessionTitle is the first line of the prompt, cut to 80 characters.
func sessionTitle(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	r := []rune(strings.TrimSpace(line))
	switch {
	case len(r) == 0:
		return "New session"
	case len(r) > maxSessionTitle:
		return string(r[:maxSessionTitle-1]) + "…"
	}
	return string(r)
}

// terminalName is "<agent>-<first 3 words>" in lower case.
func terminalName(agent, text string) string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(words) == 0 {
		return agent + "-session"
	}
	return agent + "-" + strings.Join(words[:min(3, len(words))], "-")
}
