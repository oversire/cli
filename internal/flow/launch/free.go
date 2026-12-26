package launch

// A session with no item: the rules of the New session panel of the app.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
)

const (
	maxSessionTitle = 80

	defaultFilesPrompt  = "{text}\n\nAttached files:\n{paths}"
	defaultIntakePrompt = "{text}\n\nThe intake item of this session is {key}."
)

func (d *Desk) newSession(ctx context.Context, c app.Call) (app.Answer, error) {
	var in NewSession
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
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
func (d *Desk) New(ctx context.Context, who event.Actor, n NewSession) (Started, error) {
	var none Started
	f, err := d.checkNew(n)
	if err != nil {
		return none, err
	}
	key := f.project.Summary.Identifier
	project := f.set.Project(key)
	standard := cmp.Or(project.Agent, f.set.Projects.Runtime.Agent)
	name := cmp.Or(n.Agent, standard)
	title, terminal := sessionTitle(f.text), terminalName(strings.TrimPrefix(name, "orca:"), f.text)
	agent, err := d.agentOn(f.member.Machine, name, f.project.ProjectSnapshot, Vars{Name: terminal, Key: key, Title: title})
	if err != nil {
		return none, err
	}
	if name == standard && project.AgentModel != "" {
		agent.Model = project.AgentModel
	}

	var item intakeItem
	var note string
	prompt := f.text
	switch {
	case n.Intake:
		if item, note, err = d.intake(ctx, who, f, cmp.Or(strings.TrimSpace(n.Title), title), n.Files); err != nil {
			return none, err
		}
		prompt = intakePrompt(f, item, n.Files)
	case len(n.Files) > 0:
		if prompt, err = d.filesPrompt(ctx, f, n.Files); err != nil {
			return none, err
		}
	}

	req := session.LaunchRequest{Repo: f.folder, Prompt: prompt, Title: terminal, InPlace: true}
	agent.Apply(&req)
	s, err := d.open(ctx, f.member.Machine, "", req)
	if err != nil {
		if item.Key != "" {
			err = fmt.Errorf("%s is in the intake, but the session did not start: %w", item.Key, err)
		}
		return none, err
	}
	s.Note = strings.TrimSpace(s.Note + " " + note)
	return s, nil
}

// freeStart is the checked part of a session with no item. text is the prompt with no outer space.
type freeStart struct {
	project work.Snap
	set     settings.Settings
	folder  string
	member  fleet.GroupMember
	text    string
}

// checkNew makes each check of New that needs no agent.
func (d *Desk) checkNew(n NewSession) (freeStart, error) {
	var none freeStart
	if list, err := d.o.Board.Projects(); err != nil {
		return none, err
	} else if len(list) == 0 || strings.TrimSpace(n.Project) == "" {
		return none, app.NotAllowed("Track a project first.")
	}
	p, err := d.o.Board.Project(strings.TrimSpace(n.Project))
	if err != nil {
		return none, err
	}
	key, set := p.Summary.Identifier, d.o.Settings.Now()
	folder := SavedRoot(set, p.ProjectSnapshot)
	if folder == "" {
		return none, app.NotAllowed("Set the folder of %s in the project settings.", key)
	}
	member, ok := d.member(cmp.Or(n.Machine, d.Machine()))
	if !ok {
		return none, app.NotAllowed("No machine %s in the group.", cmp.Or(n.Machine, d.Machine()))
	}
	text := strings.TrimSpace(n.Prompt)
	if text == "" && len(n.Files) == 0 {
		return none, app.NotAllowed("Type a prompt or attach a file.")
	}
	if n.Intake && p.Intake == nil {
		return none, app.NotAllowed("Intake is off for %s.", key)
	}
	size, err := d.uploaded(n.Files)
	if err != nil {
		return none, err
	}
	if limit := set.Projects.Capture.Session.MaxBytes; !n.Intake && size > int64(limit) {
		return none, app.NotAllowed("Files are over %d MB. Turn on intake to send them.", limit>>20)
	}
	return freeStart{project: p, set: set, folder: folder, member: member, text: text}, nil
}

// intake makes the intake item of a new session and adds the files. note names the files that did not upload.
func (d *Desk) intake(ctx context.Context, who event.Actor, f freeStart, title string, files []string) (intakeItem, string, error) {
	key := f.project.Summary.Identifier
	var item intakeItem
	if err := d.o.Acts.Invoke(ctx, who, "intake.create", map[string]any{"project": key, "title": title, "body": f.text}, &item); err != nil {
		return item, "", err
	}
	return item, d.attach(ctx, who, key, item, files), nil
}

// intakePrompt fills the prompt of a session with an intake item. With no file, the lines about the files drop.
func intakePrompt(f freeStart, item intakeItem, files []string) string {
	template := cmp.Or(f.set.Projects.Runtime.SessionIntakePrompt, defaultIntakePrompt)
	if len(files) == 0 {
		var lines []string
		for line := range strings.SplitSeq(template, "\n") {
			if !strings.Contains(line, "{item}") {
				lines = append(lines, line)
			}
		}
		template = strings.Join(lines, "\n")
	}
	return strings.TrimSpace(strings.NewReplacer("{text}", f.text, "{key}", item.Key, "{item}", item.ID, "{intake}", item.Intake.ID,
		"{workspace}", f.project.Summary.Ref.Account.ID, "{project}", f.project.Summary.Identifier).Replace(template))
}

// filesPrompt gives the files to the machine of the session and fills the prompt that names them.
func (d *Desk) filesPrompt(ctx context.Context, f freeStart, files []string) (string, error) {
	paths := files
	if f.member.Machine != d.o.Group.Self().Machine {
		var err error
		if paths, err = d.copyFiles(ctx, f.member.Machine, files); err != nil {
			return "", err
		}
	}
	return strings.TrimSpace(strings.NewReplacer("{text}", f.text, "{paths}", strings.Join(paths, "\n")).
		Replace(cmp.Or(f.set.Projects.Runtime.SessionFilesPrompt, defaultFilesPrompt))), nil
}

// InCheckout makes each check of a session in the checkout of p, and gives its start, so that a caller can make the
// item of the session between the two. The start links the session to the item key.
func (d *Desk) InCheckout(ctx context.Context, p source.ProjectSnapshot, title string) (
	func(ctx context.Context, key, prompt string) (Started, error), error) {
	set, id := d.o.Settings.Now(), p.Summary.Identifier
	folder := SavedRoot(set, p)
	if folder == "" {
		return nil, app.NotAllowed("Set the folder of %s in the project settings.", id)
	}
	project := set.Project(id)
	agent, err := d.Agent(cmp.Or(project.Agent, set.Projects.Runtime.Agent), p,
		Vars{Name: "snap-" + strings.ToLower(id), Key: id, Title: title})
	if err != nil {
		return nil, err
	}
	agent.Model = cmp.Or(project.AgentModel, agent.Model)
	machine := d.Machine()
	var page session.DaemonRuntimesPage
	if err := d.Call(ctx, machine, methodGet, "/v1/runtimes", nil, &page); err != nil {
		return nil, err
	}
	if pick(page.Runtimes, session.LaunchRequest{RuntimeAgent: agent.RuntimeAgent}) == "" {
		return nil, app.NotAllowed("%s has no agent runtime that runs.", machine)
	}
	return func(ctx context.Context, key, prompt string) (Started, error) {
		req := session.LaunchRequest{Repo: folder, Prompt: prompt, Title: "snap-" + key, InPlace: true}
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
			return 0, app.NotAllowed("%s is not an uploaded file.", p)
		}
		size += info.Size()
	}
	return size, nil
}

// attach adds the files to the intake item. A file that does not upload does not stop the start: the note names it.
func (d *Desk) attach(ctx context.Context, who event.Actor, project string, item intakeItem, paths []string) string {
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
		var res session.WorkspaceFilesResult
		body := session.WorkspaceFiles{Files: []session.WorkspaceFile{{Name: filepath.Base(p), Data: data}}}
		if err := d.reach(ctx, machine, sendWait, methodPost, "/v1/files", body, &res); err != nil {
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
