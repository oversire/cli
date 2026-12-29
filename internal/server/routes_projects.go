package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/settings"
)

// AccountLabel is a defined agent account: its id and its name in the texts.
type AccountLabel struct{ ID, Label string }

// ProjectSources are the parts of the daemon that the project actions read.
type ProjectSources struct {
	Projects func() []settings.Project                     // the tracked projects
	Agents   func(ctx context.Context) []string            // the agents that a project can name
	Accounts func() []AccountLabel                         // the defined agent accounts
	Branch   func(ctx context.Context, repo string) string // the default branch of owner/name, or ""
}

// ProjectActions are the actions on the settings of one project.
type ProjectActions struct {
	b   *settings.Book
	src ProjectSources
}

// NewProjectActions gives the project actions over the settings book.
func NewProjectActions(b *settings.Book, src ProjectSources) *ProjectActions {
	return &ProjectActions{b: b, src: src}
}

// Actions gives the entries of the table.
func (a *ProjectActions) Actions() []Action {
	project := ActionArg{Name: "project", Type: ArgString, Help: "The project identifier.", Required: true}
	read := []ActionArg{
		{Name: "project", Type: ArgString, Help: "The project identifier. Optional."},
		{Name: "key", Type: ArgString, Help: "An item key, for example OVERSIRE-12."},
		{Name: "dirs", Type: ArgStrings, Help: "Folders of the caller. The workspace folder that holds one of them picks the project."},
	}
	str := func(name, help string) ActionArg { return ActionArg{Name: name, Type: ArgString, Help: help} }
	return []Action{
		{ID: "project.setLook", Title: "Set the look of a project", Kind: ActionChange, Command: "project look",
			Help: "Changes how a project shows: the source of its icon, the color of its letter, and if it is hidden, muted or a favorite. " +
				"A missing arg stays as it is. Returns the changed fields.",
			Args: []ActionArg{project,
				str("icon", "auto, upload, tracker, letter, repo:owner/name or org:name."),
				str("color", "#RRGGBB, or none."),
				{Name: "hidden", Type: ArgBool, Help: "True: the sidebar does not show the project."},
				{Name: "muted", Type: ArgBool, Help: "True: the project sends no notice."},
				{Name: "favorite", Type: ArgBool, Help: "True: the project is first in the sidebar."}},
			Run: a.setLook},
		{ID: "project.artifacts", Title: "Artifact target", Kind: ActionRead, Command: "project artifacts", Args: []ActionArg{project},
			Help: "Gives where the new artifacts of a project go. Returns {project, target, label}: the raw target (mac or claude:<name>; null is This Mac) and its title.",
			Run:  a.artifacts},
		{ID: "project.setArtifacts", Title: "Set the artifact target", Kind: ActionChange, Command: "project artifacts",
			Help: "Changes where the new artifacts of a project go: mac, claude:<name> (a defined account of Claude of home); none goes back to This Mac. " +
				"The old artifacts stay: run oversire artifact move to move them. Returns {project, target, label}, as project.artifacts does.",
			Args: []ActionArg{project, {Name: "to", Type: ArgString, Help: "mac, claude:<name> or none.", Required: true}},
			Run:  a.setArtifacts},
		{ID: "project.links", Title: "Project links", Kind: ActionRead, Command: "project links", Args: read,
			Help: "Gives the Links card of a project: the GitHub links, the workspace folder and the branch template. Give `project`, or `key` and `dirs` (folders) to find the project. " +
				"Returns {project, github, root, branchTemplate, missing}. missing lists the repos of the workspace folder that no link covers.",
			Run: a.links},
		{ID: "project.setLinks", Title: "Set the project links", Kind: ActionChange, Command: "project links",
			Help: "Changes the Links card of a project. A missing arg stays as it is. Returns the new links, as project.links does.",
			Args: []ActionArg{project,
				{Name: "add", Type: ArgStrings, Help: "GitHub links to add: an org or owner/repo."},
				{Name: "remove", Type: ArgStrings, Help: "GitHub links to remove."},
				{Name: "set", Type: ArgStrings, Help: "Replaces all GitHub links. Not with add or remove."},
				str("root", "The workspace folder, an absolute path. An empty string clears it."),
				str("branchTemplate", "The branch name template. An empty string clears it.")},
			Run: a.setLinks},
		{ID: "project.sessions", Title: "Sessions open in", Kind: ActionRead, Command: "project sessions", Args: read,
			Help: "Gives where the sessions of a project open, and with which agent and model. `openIn` tab: each session is a pane of the tab of its epic, " +
				"else of its parent item, else of the item, in the main workspace `root`; the code goes to the group `group`. workspace: an own Orca workspace for each item. " +
				"`agent` is the agent of the sessions, or null for the default agent of OverSire; `model` is its model, or null for the default of the agent. " +
				"Give `project`, or `key` and `dirs` (folders) to find the project. Returns {project, openIn, root, group, agent, model}.",
			Run: a.sessions},
		{ID: "project.setSessions", Title: "Set where sessions open", Kind: ActionChange, Command: "project sessions",
			Help: "Changes the sessions of a project: `openIn` tab (a pane of a tab of the main workspace) or workspace (an own Orca workspace for each item); " +
				"`agent` (an agent name, or `orca:<id>` for an agent kind of Orca; empty: the default agent of OverSire); " +
				"`model` (the model of that agent; empty: the default of the agent). A missing arg stays. Returns the setting, as project.sessions does.",
			Args: []ActionArg{project,
				str("openIn", "tab or workspace."),
				str("agent", "The agent of the sessions: an agent name, or orca:<id> for an agent kind of Orca. Empty: the default agent of OverSire."),
				str("model", "The model of that agent. Empty: the default of the agent.")},
			Run: a.setSessions},
		{ID: "project.review", Title: "Review setting", Kind: ActionRead, Command: "project review", Args: read,
			Help: "Gives where the code of a project is reviewed: in OverSire or as a pull request. Give `project`, or `key` and `dirs` (folders) to find the project. " +
				"Returns {project, mode, effective, detected, root, repos, merge, shipMerges, cleanup, line}.",
			Run: a.review},
		{ID: "project.setReview", Title: "Set the review setting", Kind: ActionChange, Command: "project review",
			Help: "Changes where the code of a project is reviewed. A missing arg stays as it is. Returns the new review setting, as project.review does.",
			Args: []ActionArg{project,
				str("mode", "auto, local or pr."),
				{Name: "bases", Type: ArgObject, Help: "The base branch of each repo: folder name to branch. An empty branch clears the base."},
				str("merge", "squash, merge or rebase."),
				{Name: "shipMerges", Type: ArgBool, Help: "True: an agent merges the pull request when CI passes."},
				{Name: "landMerges", Type: ArgBool, Help: "The old name of shipMerges. Read for one release."},
				{Name: "cleanup", Type: ArgBool, Help: "True: remove the worktree group after the merge."}},
			Run: a.setReview},
	}
}

// Match gives the project of a read: the explicit project, else the project of the key, else the project with the
// longest workspace folder that holds a dir. Two projects with the same folder give no project.
func (a *ProjectActions) Match(c Call) (settings.Project, error) {
	var in struct {
		Project string   `json:"project"`
		Key     string   `json:"key"`
		Dirs    []string `json:"dirs"`
	}
	if err := c.Decode(&in); err != nil {
		return settings.Project{}, err
	}
	projects := a.src.Projects()
	find := func(name string) (settings.Project, bool) {
		i := slices.IndexFunc(projects, func(p settings.Project) bool { return strings.EqualFold(p.Identifier, name) })
		if i < 0 {
			return settings.Project{}, false
		}
		return projects[i], true
	}
	none := func() (settings.Project, error) {
		at := in.Project
		if at == "" && len(in.Dirs) > 0 {
			at = in.Dirs[0]
		}
		return settings.Project{}, errors.New("No project matches " + cmp.Or(at, in.Key, "here") + ". Pass --project.")
	}
	if in.Project != "" {
		if p, ok := find(in.Project); ok {
			return p, nil
		}
		return none()
	}
	if ident := in.Key; ident != "" {
		if i := strings.LastIndex(ident, "-"); i >= 0 {
			ident = ident[:i]
		}
		if p, ok := find(ident); ok {
			return p, nil
		}
	}
	if p, ok := a.b.Now().Under(projects, in.Dirs); ok {
		return p, nil
	}
	return none()
}

// Named gives the project of a change.
func (a *ProjectActions) Named(name string) (settings.Project, error) {
	for _, p := range a.src.Projects() {
		if strings.EqualFold(p.Identifier, name) {
			return p, nil
		}
	}
	return settings.Project{}, NotAllowed("OverSire has no loaded project %s.", name)
}

func (a *ProjectActions) local(p settings.Project) settings.ProjectSettings {
	return a.b.Now().Project(p.Identifier)
}

// root gives the workspace folder of a project, or "".
func (a *ProjectActions) root(p settings.Project) string {
	return a.b.Now().Root(p)
}

func (a *ProjectActions) reviewOf(ctx context.Context, p settings.Project) Answer {
	s := a.local(p).Review
	root := a.root(p)
	_, reason := settings.Detect(root)
	r := settings.ProjectReview{Project: p.Identifier, Mode: cmp.Or(s.Mode, "auto"), Detected: reason, Root: root,
		Repos: settings.ReviewRepos(ctx, root, s.Bases), Merge: string(s.MergeMethod()), ShipMerges: s.Ships(), Cleanup: true}
	if s.Cleanup != nil {
		r.Cleanup = *s.Cleanup
	}
	r.Effective = a.b.Now().ReviewMode(p)
	for i, repo := range r.Repos {
		if repo.Repo != "" {
			r.Repos[i].GithubDefault = a.src.Branch(ctx, repo.Repo)
		}
	}
	r.Line = reviewLine(r)
	return Answer{Summary: r.Line, Data: struct {
		settings.ProjectReview
		LandMerges bool `json:"landMerges"` // the old name of shipMerges, for an older CLI (OVERSIRE-789)
	}{r, r.ShipMerges}}
}

// reviewLine is the "This session" review line of the ticket skill.
func reviewLine(r settings.ProjectReview) string {
	switch r.Effective {
	case "local":
		return "- Review: in OverSire. Ship merges locally. No push."
	case "pr":
	default:
		return "- Review: unknown. " + settings.NoRoot
	}
	base := func(repo settings.ProjectReviewRepo) string {
		return cmp.Or(repo.Base, repo.GithubDefault, "GitHub default")
	}
	bases := "GitHub default"
	switch {
	case len(r.Repos) == 1:
		bases = base(r.Repos[0])
	case len(r.Repos) > 1:
		var each []string
		for _, repo := range r.Repos {
			each = append(each, repo.Folder+" "+base(repo))
		}
		bases = strings.Join(each, ", ")
	}
	merge, ship := r.Merge, "no"
	if merge == "merge" {
		merge = "merge commit"
	}
	if r.ShipMerges {
		ship = "yes"
	}
	return "- Review: pull request. Base: " + bases + ". Merge: " + merge + ". Ship merges: " + ship + "."
}

func (a *ProjectActions) review(ctx context.Context, c Call) (Answer, error) {
	p, err := a.Match(c)
	if err != nil {
		return Answer{}, err
	}
	return a.reviewOf(ctx, p), nil
}

// reviewArgs are the args of project.setReview. A nil field stays.
type reviewArgs struct {
	Project    string          `json:"project"`
	Mode       *string         `json:"mode"`
	Merge      *string         `json:"merge"`
	Bases      json.RawMessage `json:"bases"`
	ShipMerges *bool           `json:"shipMerges"`
	LandMerges *bool           `json:"landMerges"`
	Cleanup    *bool           `json:"cleanup"`
}

func (in reviewArgs) ship() *bool { return cmp.Or(in.ShipMerges, in.LandMerges) }

// check gives the bases of the args, or the error of args that give no good change.
func (in reviewArgs) check() (map[string]string, error) {
	if in.Mode != nil && !slices.Contains([]string{"auto", "local", "pr"}, *in.Mode) {
		return nil, errors.New("mode is auto, local or pr.") //nolint:staticcheck // a person reads the text
	}
	if in.Merge != nil && !slices.Contains([]string{"squash", "merge", "rebase"}, *in.Merge) {
		return nil, errors.New("merge is squash, merge or rebase.") //nolint:staticcheck // a person reads the text
	}
	var bases map[string]string
	if in.Bases != nil && json.Unmarshal(in.Bases, &bases) != nil {
		return nil, errors.New("bases maps a folder name to a branch.") //nolint:staticcheck // a person reads the text
	}
	if in.Mode == nil && in.Merge == nil && in.Bases == nil && in.ship() == nil && in.Cleanup == nil {
		return nil, NotAllowed("Give a change.")
	}
	return bases, nil
}

// apply writes the change into the review settings of a project, and gives the names of the changed fields.
func (in reviewArgs) apply(review map[string]any, have settings.ReviewSettings, bases map[string]string) []string {
	var fields []string
	set := func(key, field string, changed bool, v any) {
		if changed {
			review[key], fields = v, append(fields, field)
		}
	}
	if in.Mode != nil {
		set("mode", "reviewMode", *in.Mode != cmp.Or(have.Mode, "auto"), *in.Mode)
	}
	next, changed := changedBases(have.Bases, bases)
	set("bases", "reviewBases", changed, next)
	if in.Merge != nil {
		set("merge", "reviewMerge", *in.Merge != cmp.Or(have.Merge, "squash"), *in.Merge)
	}
	if ship := in.ship(); ship != nil {
		old := cmp.Or(have.ShipMerges, have.LandMerges)
		set("shipMerges", "reviewShipMerges", *ship != (old == nil || *old), *ship)
		delete(review, "landMerges")
	}
	if in.Cleanup != nil {
		set("cleanup", "reviewCleanup", *in.Cleanup != (have.Cleanup == nil || *have.Cleanup), *in.Cleanup)
	}
	return fields
}

// changedBases puts the given bases over the ones that the project has. An empty branch clears the base.
func changedBases(have, given map[string]string) (next map[string]string, changed bool) {
	next = map[string]string{}
	maps.Copy(next, have)
	for folder, base := range given {
		base = strings.TrimSpace(base)
		changed = changed || next[folder] != base
		if base == "" {
			delete(next, folder)
		} else {
			next[folder] = base
		}
	}
	return next, changed
}

func (a *ProjectActions) setReview(ctx context.Context, c Call) (Answer, error) {
	var in reviewArgs
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	p, err := a.Named(in.Project)
	if err != nil {
		return Answer{}, err
	}
	bases, err := in.check()
	if err != nil {
		return Answer{}, err
	}
	have := a.local(p).Review
	err = a.b.EditProject(ctx, c.Who, p.Identifier, func(project, _ map[string]any) ([]string, error) {
		return in.apply(settings.Object(project, "review"), have, bases), nil
	})
	if err != nil {
		return Answer{}, err
	}
	return a.reviewOf(ctx, p), nil
}

func (a *ProjectActions) linksOf(ctx context.Context, p settings.Project) Answer {
	local := a.local(p)
	r := settings.ProjectLinks{Project: p.Identifier, Github: append([]string{}, local.GitHub...), Root: a.root(p),
		BranchTemplate: local.BranchTemplate, Missing: []string{}}
	for _, repo := range settings.ReviewRepos(ctx, r.Root, nil) {
		owner, _, _ := strings.Cut(repo.Repo, "/")
		if repo.Repo != "" && !hasFold(r.Github, repo.Repo) && !hasFold(r.Github, owner) {
			r.Missing = append(r.Missing, repo.Repo)
		}
	}
	line := p.Identifier + " links: " + cmp.Or(strings.Join(r.Github, ", "), "none") + "."
	if r.Root != "" {
		line += " Workspace: " + r.Root + "."
	}
	if len(r.Missing) > 0 {
		line += " Not linked: " + strings.Join(r.Missing, ", ") + "."
	}
	return Answer{Summary: line, Data: r}
}

func hasFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(e string) bool { return strings.EqualFold(e, s) })
}

func (a *ProjectActions) links(ctx context.Context, c Call) (Answer, error) {
	p, err := a.Match(c)
	if err != nil {
		return Answer{}, err
	}
	return a.linksOf(ctx, p), nil
}

// linksArgs are the args of project.setLinks. A nil field stays.
type linksArgs struct {
	Project        string   `json:"project"`
	Add            []string `json:"add"`
	Remove         []string `json:"remove"`
	Set            []string `json:"set"` // nil: keep
	Root           *string  `json:"root"`
	BranchTemplate *string  `json:"branchTemplate"`
}

func (in linksArgs) check() error {
	if len(in.Add) == 0 && len(in.Remove) == 0 && in.Set == nil && in.Root == nil && in.BranchTemplate == nil {
		return NotAllowed("Give a change.")
	}
	if in.Set != nil && len(in.Add)+len(in.Remove) > 0 {
		return NotAllowed("Give set, or add and remove. Not both.")
	}
	return nil
}

// links gives the GitHub links of a project after the change. old are the links that it has.
func (in linksArgs) links(identifier string, old []string) ([]string, error) {
	add, err := cleanLinks(in.Add)
	if err != nil {
		return nil, err
	}
	remove, err := cleanLinks(in.Remove)
	if err != nil {
		return nil, err
	}
	github := slices.Clone(old)
	if in.Set != nil {
		if github, err = cleanLinks(in.Set); err != nil {
			return nil, err
		}
	}
	for _, l := range remove {
		if !hasFold(github, l) {
			return nil, NotAllowed("%s has no GitHub link %s. Links: %s.", identifier, l, cmp.Or(strings.Join(old, ", "), "none"))
		}
		github = slices.DeleteFunc(github, func(e string) bool { return strings.EqualFold(e, l) })
	}
	for _, l := range add {
		if !hasFold(github, l) {
			github = append(github, l)
		}
	}
	return github, nil
}

// root gives the workspace folder after the change.
func (in linksArgs) root(old string) (string, error) {
	if in.Root == nil {
		return old, nil
	}
	root := strings.TrimSpace(*in.Root)
	if root != "" && !filepath.IsAbs(root) && !strings.HasPrefix(root, "/") && !strings.HasPrefix(root, "~") {
		return "", errors.New("The workspace folder " + root + " is not an absolute path.")
	}
	if len(root) > 1 {
		root = strings.TrimSuffix(root, "/")
	}
	return root, nil
}

func cleanLinks(list []string) ([]string, error) {
	out := []string{}
	for _, l := range list {
		n, ok := settings.NormalLink(l)
		if !ok {
			return nil, errors.New(l + " is not an org or owner/repo.")
		}
		if !hasFold(out, n) {
			out = append(out, n)
		}
	}
	return out, nil
}

func (a *ProjectActions) setLinks(ctx context.Context, c Call) (Answer, error) {
	var in linksArgs
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	p, err := a.Named(in.Project)
	if err != nil {
		return Answer{}, err
	}
	if err := in.check(); err != nil {
		return Answer{}, err
	}
	have := a.local(p)
	github, err := in.links(p.Identifier, have.GitHub)
	if err != nil {
		return Answer{}, err
	}
	old := a.root(p)
	root, err := in.root(old)
	if err != nil {
		return Answer{}, err
	}
	err = a.b.EditProject(ctx, c.Who, p.Identifier, func(project, roots map[string]any) ([]string, error) {
		var fields []string
		if !slices.Equal(github, have.GitHub) {
			project["github"], fields = github, append(fields, "github")
		}
		if root != old {
			delete(project, "orcaRoot")
			key := p.StoreKey()
			delete(roots, key)
			if root != "" {
				project["orcaRoot"], roots[key] = root, root
			}
			fields = append(fields, "orcaRoot")
		}
		if t := in.BranchTemplate; t != nil && strings.TrimSpace(*t) != have.BranchTemplate {
			delete(project, "branchTemplate")
			if v := strings.TrimSpace(*t); v != "" {
				project["branchTemplate"] = v
			}
			fields = append(fields, "branchTemplate")
		}
		return fields, nil
	})
	if err != nil {
		return Answer{}, err
	}
	return a.linksOf(ctx, p), nil
}

func (a *ProjectActions) sessionsOf(p settings.Project) Answer {
	local := a.local(p)
	r := struct {
		Project string `json:"project"`
		OpenIn  string `json:"openIn"`
		Root    string `json:"root,omitempty"`
		Group   string `json:"group"`
		Agent   string `json:"agent,omitempty"`
		Model   string `json:"model,omitempty"`
	}{p.Identifier, "tab", a.root(p), ".wt/{key}", local.Agent, local.AgentModel}
	where := ""
	if r.Root != "" {
		where = " in " + r.Root
	}
	line := p.Identifier + " sessions open as tabs" + where + ": one tab for each epic."
	if local.SessionsIn == "workspace" {
		r.OpenIn = "workspace"
		line = p.Identifier + " sessions open in an own Orca workspace" + where + " for each item."
	}
	line += " Code goes to " + r.Group + "."
	switch {
	case r.Model != "":
		line += " Sessions use " + cmp.Or(r.Agent, "the default agent") + " with model " + r.Model + "."
	case r.Agent != "":
		line += " Sessions use " + r.Agent + "."
	}
	return Answer{Summary: line, Data: r}
}

func (a *ProjectActions) sessions(_ context.Context, c Call) (Answer, error) {
	p, err := a.Match(c)
	if err != nil {
		return Answer{}, err
	}
	return a.sessionsOf(p), nil
}

// sessionsArgs are the args of project.setSessions. A nil field stays.
type sessionsArgs struct {
	Project string  `json:"project"`
	OpenIn  *string `json:"openIn"`
	Agent   *string `json:"agent"`
	Model   *string `json:"model"`
}

// sessionValues gives the keys that the args change, each with its new value. An empty value clears the key.
func (a *ProjectActions) sessionValues(ctx context.Context, in sessionsArgs, have settings.ProjectSettings) (map[string]string, error) {
	values := map[string]string{}
	if in.OpenIn != nil {
		if v := strings.ToLower(*in.OpenIn); v != "tab" && v != "workspace" {
			return nil, errors.New("openIn is tab or workspace.") //nolint:staticcheck // a person reads the text
		} else if v != cmp.Or(have.SessionsIn, "tab") {
			values["sessionsIn"] = v
		}
	}
	if in.Agent != nil {
		name := strings.TrimSpace(*in.Agent)
		if name != "" {
			if agents := a.src.Agents(ctx); !slices.Contains(agents, name) {
				return nil, NotAllowed("There is no agent %s. The agents: %s.", name, strings.Join(agents, ", "))
			}
		}
		if name != have.Agent {
			values["agent"] = name
		}
	}
	if in.Model != nil && strings.TrimSpace(*in.Model) != have.AgentModel {
		values["agentModel"] = strings.TrimSpace(*in.Model)
	}
	return values, nil
}

func (a *ProjectActions) setSessions(ctx context.Context, c Call) (Answer, error) {
	var in sessionsArgs
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	p, err := a.Named(in.Project)
	if err != nil {
		return Answer{}, err
	}
	if in.OpenIn == nil && in.Agent == nil && in.Model == nil {
		return Answer{}, NotAllowed("Give a change.")
	}
	values, err := a.sessionValues(ctx, in, a.local(p))
	if err != nil {
		return Answer{}, err
	}
	err = a.b.EditProject(ctx, c.Who, p.Identifier, func(project, _ map[string]any) ([]string, error) {
		var fields []string
		for _, key := range []string{"sessionsIn", "agent", "agentModel"} {
			v, ok := values[key]
			if !ok {
				continue
			}
			delete(project, key)
			if v != "" {
				project[key] = v
			}
			fields = append(fields, key)
		}
		return fields, nil
	})
	if err != nil {
		return Answer{}, err
	}
	return a.sessionsOf(p), nil
}

// targetLabel gives the words of an artifact target.
func (a *ProjectActions) targetLabel(target string) string {
	name, claude := strings.CutPrefix(target, "claude:")
	if !claude {
		return "This Mac"
	}
	for _, d := range a.src.Accounts() {
		if d.ID == target {
			return d.Label
		}
	}
	return "Claude · " + strings.ToUpper(name[:1]) + name[1:] + " (no account)"
}

func (a *ProjectActions) artifactsOf(p settings.Project) (Answer, string) {
	target := a.local(p).ArtifactTarget()
	label := a.targetLabel(target)
	r := struct {
		Project string  `json:"project"`
		Target  *string `json:"target"`
		Label   string  `json:"label"`
	}{Project: p.Identifier, Label: label}
	if target != "" {
		r.Target = &target
	}
	return Answer{Summary: "New artifacts of " + p.Identifier + " go to " + label + ".", Data: r}, target
}

func (a *ProjectActions) artifacts(_ context.Context, c Call) (Answer, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	p, err := a.Named(in.Project)
	if err != nil {
		return Answer{}, err
	}
	answer, _ := a.artifactsOf(p)
	return answer, nil
}

func (a *ProjectActions) setArtifacts(ctx context.Context, c Call) (Answer, error) {
	var in struct {
		Project string `json:"project"`
		To      string `json:"to"`
	}
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	p, err := a.Named(in.Project)
	if err != nil {
		return Answer{}, err
	}
	if in.To != "none" && (settings.ProjectSettings{Artifacts: in.To}).ArtifactTarget() == "" {
		return Answer{}, errors.New("to is mac, claude:<name> or none.") //nolint:staticcheck // a person reads the text
	}
	// The row is written also when the target stays.
	err = a.b.EditProject(ctx, c.Who, p.Identifier, func(project, _ map[string]any) ([]string, error) {
		delete(project, "artifacts")
		if in.To != "none" {
			project["artifacts"] = in.To
		}
		return []string{"artifacts"}, nil
	})
	if err != nil {
		return Answer{}, err
	}
	answer, target := a.artifactsOf(p)
	if target != "" {
		answer.Summary += " Run oversire artifact move --project " + p.Identifier + " --to " + target + " to move the old ones."
	}
	return answer, nil
}

var colorRE = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

// iconChoice gives the stored form of an icon choice: empty is auto.
func iconChoice(v string) (string, bool) {
	switch kind, value, _ := strings.Cut(v, ":"); {
	case v == "auto":
		return "", true
	case v == "upload" || v == "tracker" || v == "letter":
		return v, true
	case kind == "repo" || kind == "org":
		g, ok := settings.NormalLink(value)
		return kind + ":" + g, ok && strings.Contains(g, "/") == (kind == "repo")
	}
	return "", false
}

// lookArgs are the args of project.setLook. A nil field stays.
type lookArgs struct {
	Project  string  `json:"project"`
	Icon     *string `json:"icon"`
	Color    *string `json:"color"`
	Hidden   *bool   `json:"hidden"`
	Muted    *bool   `json:"muted"`
	Favorite *bool   `json:"favorite"`
}

// values gives the keys that the args change. A nil value removes the key.
func (in lookArgs) values() (map[string]any, error) {
	values := map[string]any{} // nil removes the key
	if in.Icon != nil {
		icon, ok := iconChoice(*in.Icon)
		if !ok {
			return nil, NotAllowed("The icon is auto, upload, tracker, letter, repo:owner/name or org:name.")
		}
		values["icon"] = nil
		if icon != "" {
			values["icon"] = icon
		}
	}
	if in.Color != nil {
		switch v := *in.Color; {
		case v == "" || v == "none":
			values["color"] = nil
		case colorRE.MatchString(v):
			values["color"] = v
		default:
			return nil, NotAllowed("The color is #RRGGBB or none.")
		}
	}
	for key, v := range map[string]*bool{"hidden": in.Hidden, "muted": in.Muted, "favorite": in.Favorite} {
		if v == nil {
			continue
		}
		values[key] = nil
		if *v {
			values[key] = true
		}
	}
	if len(values) == 0 {
		return nil, NotAllowed("Give a change.")
	}
	return values, nil
}

func (a *ProjectActions) setLook(ctx context.Context, c Call) (Answer, error) {
	var in lookArgs
	if err := c.Decode(&in); err != nil {
		return Answer{}, err
	}
	p, err := a.Named(in.Project)
	if err != nil {
		return Answer{}, err
	}
	values, err := in.values()
	if err != nil {
		return Answer{}, err
	}
	var fields []string
	err = a.b.EditProject(ctx, c.Who, p.Identifier, func(project, _ map[string]any) ([]string, error) {
		for _, key := range []string{"icon", "color", "hidden", "muted", "favorite"} {
			v, ok := values[key]
			if !ok || v == project[key] {
				continue
			}
			delete(project, key)
			if v != nil {
				project[key] = v
			}
			fields = append(fields, key)
		}
		return fields, nil
	})
	if err != nil {
		return Answer{}, err
	}
	return Answer{Summary: "The look of " + p.Identifier + " is set.", Data: map[string]any{"project": p.Identifier, "fields": fields}}, nil
}
