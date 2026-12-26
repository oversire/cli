// Package launch starts the agent sessions of the items (OVERSIRE-1271). It has the rules of a start: the agent, the
// prompt, the folder, the tab and the machine. It also holds the types of a start: a new session, its choices and the
// agent link of an item.
package launch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// Options holds what a Desk reads and writes.
type Options struct {
	Board    *work.Board
	Settings *settings.Book
	Agents   *agents.Catalog
	Binder   *binding.Binder
	Bindings *binding.Index
	Group    *fleet.Roster
	Links    fleet.Collection[AgentLink]
	PlanBook func(project string) (settings.Runbook, error) // the Plan runbook of a project; nil: none
	Now      func() time.Time
	Acts     Invoker // the writes of the intake item of a new session
	Files    string  // the folder of the files of POST /v1/files
}

// Invoker runs an action of the table of the daemon for who, and reads its data into out (server.ActionBook).
type Invoker interface {
	Invoke(ctx context.Context, who event.Actor, id string, args map[string]any, out any) error
}

// Desk starts sessions on the sessions machine.
type Desk struct{ o Options }

func NewDesk(o Options) *Desk { return &Desk{o} }

// Ask is what a caller of Start chooses. An empty field takes the setting. In is tab or workspace. Note goes
// after the prompt.
type Ask struct{ Agent, Model, Root, In, Note string }

// Vars are the values of the placeholders of an agent command and env.
type Vars struct{ Name, Key, Title string }

// Place is where the session of an item starts. Tab and WorkDir are nil and empty for an own workspace.
type Place struct {
	Root, WorkDir, Branch, Group string
	Tab                          *session.LaunchTab
}

// Started is a session that a start gave.
type Started struct {
	Session session.SessionRef `json:"session"`
	Pane    string             `json:"pane,omitempty"` // the id of the session in the session list
	Machine string             `json:"machine"`
	Folder  string             `json:"folder"` // the workspace root
	Place   string             `json:"place"`  // tab or workspace
	Note    string             `json:"note,omitempty"`
	Reused  bool               `json:"reused,omitempty"` // the live session of the start key
}

const (
	inTab       = "tab"
	inWorkspace = "workspace"

	defaultPrompt = "work on {url} in worktree group {group}"
	subItemsRule  = "When you set the parent to Done, set each finished sub-item to Done too. " +
		"Leave a sub-item open only when it is not done, and say why in a comment."
	maxTabTitle = 60
)

// Machine is the machine that runs the sessions: the setting, else this machine.
func (d *Desk) Machine() string {
	return cmp.Or(d.o.Settings.Now().Sessions.Sessions, d.o.Group.Self().Machine)
}

// Linked gives the workspace of the last session that was started for the item key.
func (d *Desk) Linked(key string) (workspace string, ok bool) {
	l, ok, err := d.o.Links.Get(key)
	return l.Workspace.ID, ok && err == nil
}

// Start starts the agent of the item key. One item has one live Work session.
func (d *Desk) Start(ctx context.Context, who event.Actor, key string, a Ask) (Started, error) {
	it, err := d.o.Board.Item(key)
	if err != nil {
		return Started{}, err
	}
	in := strings.ToLower(a.In)
	if in != "" && in != inTab && in != inWorkspace {
		return Started{}, errors.New("in is tab or workspace.") //nolint:staticcheck // a person reads the text
	}
	key = it.Item.Key
	set := d.o.Settings.Now()
	project := set.Project(it.Project.Summary.Identifier)
	standard := cmp.Or(project.Agent, set.Projects.Runtime.Agent)
	name := cmp.Or(a.Agent, standard)
	agent, err := d.Agent(name, it.Project, Vars{Name: key, Key: key, Title: it.Item.Title})
	if err != nil {
		return Started{}, err
	}
	if name == standard && project.AgentModel != "" {
		agent.Model = project.AgentModel
	}
	agent.Model = cmp.Or(a.Model, agent.Model)
	if err := d.KeepRoot(ctx, who, it.Project, a.Root); err != nil {
		return Started{}, err
	}
	place, err := d.Place(ctx, who, it, a.Root, in)
	if err != nil {
		return Started{}, err
	}
	req := session.LaunchRequest{Repo: place.Root, Name: key, Note: it.Item.URL, Branch: place.Branch, Key: "work:" + key,
		Prompt: workPrompt(cmp.Or(project.Prompt, set.Projects.Runtime.Prompt), it.Item, place.Group), Tab: place.Tab, WorkDir: place.WorkDir}
	if note := strings.TrimSpace(a.Note); note != "" {
		req.Prompt += "\n\n" + note
	}
	agent.Apply(&req)
	if place.Tab != nil {
		req.Title = key + " · " + strings.TrimPrefix(agent.Profile, "orca:")
	}
	s, err := d.open(ctx, d.Machine(), key, req)
	if err != nil || !s.Reused {
		return s, err
	}
	return Started{}, d.Live(key)
}

// Live is the refusal of a start of the item key while its Work session is live.
func (d *Desk) Live(key string) error {
	where := d.Machine()
	if where == d.o.Group.Self().Machine {
		where = "this Mac"
	}
	return app.NotAllowed("%s has a live session on %s already, so no new session started. OverSire shows that session. "+
		"Stop it to start a new one.", key, where)
}

// open gives req to machine. With an item key, it keeps the link of the item to the session.
func (d *Desk) open(ctx context.Context, machine, key string, req session.LaunchRequest) (Started, error) {
	res, err := d.Order(ctx, machine, req, startWait)
	if err != nil {
		return Started{}, err
	}
	if res.Session == nil {
		return Started{}, fmt.Errorf("%s started no session.", machine) //nolint:staticcheck // a person reads the text
	}
	place := inWorkspace
	if req.Tab != nil {
		place = inTab
	}
	if key != "" {
		link := AgentLink{Key: key, Pane: res.PaneKey, At: d.o.Now().UTC().Truncate(time.Second), // the app reads no fraction of a second
			Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "daemon", ID: machine}, ID: res.Session.Workspace.ID}}
		if err := d.o.Links.Put(key, link); err != nil {
			slog.Warn("launch: the link of the session is not kept", "key", key, "err", err) //nolint:sloglint // the line has no trace
		}
	}
	return Started{Session: *res.Session, Pane: res.PaneKey, Machine: machine, Folder: req.Repo, Place: place, Note: res.Note, Reused: res.Reused}, nil
}

// Agent gives the launch of the agent name in the project p: the command, the env and the account.
func (d *Desk) Agent(name string, p source.ProjectSnapshot, v Vars) (session.AgentLaunch, error) {
	return d.agentOn(d.Machine(), name, p, v)
}

// agentOn is Agent for a start on the machine m.
func (d *Desk) agentOn(m, name string, p source.ProjectSnapshot, v Vars) (session.AgentLaunch, error) {
	var none session.AgentLaunch
	if id, ok := strings.CutPrefix(name, "orca:"); ok && id != "" {
		return session.AgentLaunch{Profile: name, CLI: id, RuntimeAgent: id}, nil // Orca starts its own agent kind
	}
	def, err := d.def(name)
	if err != nil {
		return none, err
	}
	if len(def.RunsOn) > 0 && !slices.Contains(def.RunsOn, m) {
		return none, fmt.Errorf("%s runs only on %s. Run sessions on is %s.", name, strings.Join(def.RunsOn, ", "), m) //nolint:staticcheck // a person reads the text
	}
	command, err := def.ResolvedCommand(v.Name, v.Key, v.Title)
	if err != nil {
		return none, fmt.Errorf("The agent command is not valid: %w", err) //nolint:staticcheck // a person reads the text
	}
	all, err := d.o.Agents.Get(agent.AllAgents)
	if err != nil && !app.NotFound.Of(err) {
		return none, err
	}
	l := session.AgentLaunch{Profile: name, CLI: def.CLI, Command: command, Mode: string(def.Mode), DefinedAccount: def.Account}
	l.Env, l.EnvSecrets = agents.Env(map[string]string{"name": v.Name, "KEY": v.Key, "key": strings.ToLower(v.Key), "title": v.Title}, all.Def, def)
	switch def.CLI {
	case "": // a terminal agent: the program of its command, with no model and no effort
		l.CLI, _, _ = strings.Cut(strings.TrimSpace(def.StartCommand()), " ")
	case "opencode", "opencode2", "gemini", "cursor": // no effort
		l.Model = def.Model
	default:
		l.Model, l.Effort = def.Model, def.Effort
	}
	target := d.o.Settings.Now().Project(p.Summary.Identifier).ArtifactTarget()
	if l.CLI == "claude" && l.DefinedAccount == "" && strings.HasPrefix(target, "claude:") {
		l.DefinedAccount = target
	}
	return l, nil
}

// def gives the agent name of the catalog, else the agent of the built-in CLI with that name.
func (d *Desk) def(name string) (agent.AgentDef, error) {
	view, err := d.o.Agents.Get(name)
	harness := agentwire.Harness(name)
	switch {
	case err == nil && name != agent.AllAgents:
		return view.Def, nil
	case err != nil && !app.NotFound.Of(err):
		return agent.AgentDef{}, err
	case harness != agentwire.Fake && harness != agentwire.Native && harness != agentwire.OpenCode2 && slices.Contains(agentwire.Harnesses(), harness):
		return agent.AgentDef{Name: name, CLI: name}, nil
	}
	return agent.AgentDef{}, app.NotAllowed("There is no agent %s.", name)
}

// SavedRoot gives the workspace folder of the project, else "".
func SavedRoot(set settings.Settings, p source.ProjectSnapshot) string {
	return cmp.Or(set.Projects.Orca.Roots[p.Summary.Ref.StoreKey()], set.Project(p.Summary.Identifier).OrcaRoot)
}

// KeepRoot saves root as the workspace folder of the project, only when the project has none.
func (d *Desk) KeepRoot(ctx context.Context, who event.Actor, p source.ProjectSnapshot, root string) error {
	if root == "" || SavedRoot(d.o.Settings.Now(), p) != "" {
		return nil
	}
	_, err := d.o.Settings.Edit(ctx, who, settings.Projects, func(v map[string]any) error {
		orca, _ := v["orca"].(map[string]any)
		if orca == nil {
			orca = map[string]any{}
		}
		roots, _ := orca["roots"].(map[string]any)
		if roots == nil {
			roots = map[string]any{}
		}
		roots[p.Summary.Ref.StoreKey()] = root
		orca["roots"] = roots
		v["orca"] = orca
		return nil
	})
	return err
}

// Place gives where the session of it starts. root "" is the saved folder of the project, and in "" the place of the
// project. An item with no worktree binding gets the default one.
func (d *Desk) Place(ctx context.Context, who event.Actor, it work.Item, root, in string) (Place, error) {
	set := d.o.Settings.Now()
	id := it.Project.Summary.Identifier
	root = cmp.Or(root, SavedRoot(set, it.Project))
	if root == "" {
		return Place{}, app.NotAllowed("%s has no saved Orca workspace. Give `root`.", id)
	}
	p := Place{Root: root, Group: ".wt/" + strings.ToLower(it.Item.Key)}
	// A folder that cannot be bound does not stop the start: it takes the default folder.
	b, bindErr := d.o.Binder.Ensure(ctx, who, it.Subject(), "session")
	if bindErr == nil {
		p.Group = b.Group
	}
	if cmp.Or(in, set.Project(id).SessionsIn) == inWorkspace {
		return p, nil
	}
	p.Tab, p.WorkDir = TabOf(it), filepath.Join(root, p.Group)
	if filepath.IsAbs(p.Group) {
		p.WorkDir = filepath.Clean(p.Group)
	}
	if bindErr == nil {
		p.Branch = b.Branch
	}
	return p, nil
}

// TabOf gives the tab of an item: of its epic, else of its parent item, else its own (OVERSIRE-1073).
func TabOf(it work.Item) *session.LaunchTab {
	cut := func(s string) string {
		r := []rune(s)
		return string(r[:min(len(r), maxTabTitle)])
	}
	if i := slices.IndexFunc(it.Project.Epics, func(e source.Epic) bool { return e.ID == it.Item.EpicID }); it.Item.EpicID != "" && i >= 0 {
		e := it.Project.Epics[i]
		title := e.Title
		if e.Key != "" {
			title = e.Key + " · " + title
		}
		return &session.LaunchTab{Key: "epic:" + e.ID, Title: cut(title)}
	}
	if i := slices.IndexFunc(it.Project.Items, func(p source.Item) bool { return p.ID == it.Item.ParentID }); it.Item.ParentID != "" && i >= 0 {
		p := it.Project.Items[i]
		return &session.LaunchTab{Key: "item:" + p.Key, Title: cut(p.Key + " · " + p.Title)}
	}
	return &session.LaunchTab{Key: "item:" + it.Item.Key, Title: it.Item.Key}
}

// workPrompt fills the template of a Work start. A URL that is not a web page gives the key, and a read hint follows.
func workPrompt(template string, item source.Item, group string) string {
	link, hint := item.URL, ""
	if u, err := url.Parse(item.URL); err != nil || u.Scheme != "http" && u.Scheme != "https" {
		link, hint = item.Key, "Read the item with `oversire item show "+item.Key+"`."
		if err == nil && u.Scheme == "bigtimer" {
			hint += " `big-timer-cli issue get " + item.Key + "` and `big-timer-cli comment list " + item.Key + "` work too."
		}
	}
	text := strings.NewReplacer("{url}", link, "{group}", group, "{KEY}", item.Key, "{key}", strings.ToLower(item.Key),
		"{title}", item.Title).Replace(cmp.Or(template, defaultPrompt))
	if hint != "" && !strings.Contains(text, "oversire item show") {
		text += "\n\n" + hint
	}
	if !strings.Contains(text, subItemsRule) {
		text += "\n\n" + subItemsRule
	}
	return text
}
