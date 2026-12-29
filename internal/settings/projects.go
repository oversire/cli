package settings

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/gitremote"
	"github.com/oversire/cli/internal/core/proc"
)

// Project is one tracked project, for the functions that read its settings.
type Project struct{ Account, ID, Identifier string }

// StoreKey is the key of projects.orca.roots.
func (p Project) StoreKey() string { return p.Account + "/" + p.ID }

//contract:actions
type MergeMethod string

const (
	MethodMerge  MergeMethod = "merge"
	MethodRebase MergeMethod = "rebase"
	MethodSquash MergeMethod = "squash"
)

// The data of the actions project.links and project.setLinks: the Links card of a project. github lists the links,
// each an org or owner/repo. root is the workspace folder. missing lists the owner/name repos of the workspace
// folder that no link covers.
//
//contract:app-call
type ProjectLinks struct {
	Project        string   `json:"project" contract:"minLength=1"`
	Github         []string `json:"github" contract:"items.minLength=1"` // each an org or owner/repo
	Root           string   `json:"root,omitempty" contract:"minLength=1"`
	BranchTemplate string   `json:"branchTemplate,omitempty" contract:"minLength=1"`
	Missing        []string `json:"missing" contract:"items.minLength=1"` // repos of the workspace folder that no link covers
}

// The data of the action project.review and the args of project.setReview (OVERSIRE-615). mode is the setting:
// auto, local or pr. effective is what applies to the folder of the call: local, pr, or unknown when the app
// cannot tell. detected says why auto chose it. repos lists the repos of the workspace folder with the base branch
// of the setting and the GitHub default. line is the text of "This session" in the ticket skill. The app renders
// it and the CLI prints it as it is.
//
//contract:app-call
//contract:raw {"properties": {"landMerges": {"description": "Deprecated. The old name of shipMerges, with the same value, for one release. Read shipMerges.", "type": "boolean"}}}
type ProjectReview struct {
	Project   string `json:"project" contract:"minLength=1"`
	Mode      string `json:"mode" contract:"enum=auto|local|pr"`         // auto, local or pr
	Effective string `json:"effective" contract:"enum=local|pr|unknown"` // local, pr or unknown
	Detected  string `json:"detected"`
	// The workspace folder of the project.
	Root  string              `json:"root,omitempty"`
	Repos []ProjectReviewRepo `json:"repos"`
	Merge string              `json:"merge" contract:"enum=squash|merge|rebase"` // squash, merge or rebase
	// An agent may merge the pull request when CI passes.
	ShipMerges bool `json:"shipMerges"`
	// Remove the worktree group after the merge.
	Cleanup bool   `json:"cleanup"`
	Line    string `json:"line"`
}

// UnmarshalJSON also reads landMerges, the old name of shipMerges, from an app before OVERSIRE-789.
func (r *ProjectReview) UnmarshalJSON(data []byte) error {
	type plain ProjectReview
	var v struct {
		plain
		ShipMerges *bool `json:"shipMerges"`
		LandMerges *bool `json:"landMerges"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*r = ProjectReview(v.plain)
	switch {
	case v.ShipMerges != nil:
		r.ShipMerges = *v.ShipMerges
	case v.LandMerges != nil:
		r.ShipMerges = *v.LandMerges
	}
	return nil
}

// Go-only: ProjectReviewRepo is one repo of the workspace folder of a project.
type ProjectReviewRepo struct {
	Folder string `json:"folder" contract:"minLength=1"`
	// owner/name.
	Repo string `json:"repo,omitempty"`
	// The base branch of the setting. Absent: the GitHub default.
	Base          string `json:"base,omitempty"`
	GithubDefault string `json:"githubDefault,omitempty"`
}

// ProjectSettings is one entry of projects.settings: the keys that the daemon reads.
type ProjectSettings struct {
	Icon           string            `json:"icon"`  // auto (the default), upload, tracker, letter, repo:o/r or org:o
	Color          string            `json:"color"` // #RRGGBB
	Hidden         bool              `json:"hidden"`
	Muted          bool              `json:"muted"`
	Favorite       bool              `json:"favorite"`
	Notifications  json.RawMessage   `json:"notifications,omitempty"` // an override of notices.items
	Categories     map[string]string `json:"categories"`
	GitHub         []string          `json:"github"` // each an org or owner/repo
	OrcaRoot       string            `json:"orcaRoot"`
	BranchTemplate string            `json:"branchTemplate"`
	Agent          string            `json:"agent"`
	AgentModel     string            `json:"agentModel"`
	Prompt         string            `json:"prompt"`     // wins over projects.runtime.prompt
	SessionsIn     string            `json:"sessionsIn"` // tab (the default) or workspace
	Artifacts      string            `json:"artifacts"`
	Review         ReviewSettings    `json:"review"`
	Runbook        string            `json:"runbook"`     // ships an item; empty: the runbook ship
	PlanRunbook    string            `json:"planRunbook"` // empty: the runbook plan
	NoSpec         string            `json:"noSpec"`      // plan (the default) or hold
	Queue          QueueRules        `json:"queue"`
	CloseDoneEpics *bool             `json:"closeDoneEpics"`
	// FoldSubitems shows the code reviews of the sub-items in the row of the parent. Absent: on.
	FoldSubitems *bool `json:"foldSubitems,omitempty"`
}

// QueueRules are the queue rules of a project.
type QueueRules struct {
	StartWhen string `json:"startWhen"` // slot (the default), ciPassed, done or tonight
	AfterPlan string `json:"afterPlan"` // ship (the default) or stop
}

// ReviewSettings says where the code of a project is reviewed. A missing key has its default.
type ReviewSettings struct {
	Mode       string            `json:"mode"`  // auto (the default), local or pr
	Bases      map[string]string `json:"bases"` // the base branch by repo folder
	Merge      string            `json:"merge"` // squash (the default), merge or rebase
	ShipMerges *bool             `json:"shipMerges"`
	LandMerges *bool             `json:"landMerges"` // the key before OVERSIRE-789
	Cleanup    *bool             `json:"cleanup"`
}

// Ships tells if an agent can merge in the project. The default is true.
func (r ReviewSettings) Ships() bool {
	ship := cmp.Or(r.ShipMerges, r.LandMerges)
	return ship == nil || *ship
}

// MergeMethod gives squash (the default), merge or rebase.
func (r ReviewSettings) MergeMethod() MergeMethod {
	return MergeMethod(cmp.Or(r.Merge, "squash"))
}

// ArtifactTarget gives mac or claude:<name>. It gives "" for no target, which is This Mac.
func (p ProjectSettings) ArtifactTarget() string {
	if _, account, err := ParseArtifactTarget(p.Artifacts); err != nil || p.Artifacts != "mac" && account == "" {
		return ""
	}
	return p.Artifacts
}

// Under gives the project with the longest workspace folder that holds a dir. Two projects with the same folder give
// no project.
func (s Settings) Under(projects []Project, dirs []string) (Project, bool) {
	var best []Project
	longest := 0
	for _, p := range projects {
		root := s.Root(p)
		if root == "" {
			continue
		}
		root = filepath.Clean(Expand(root))
		if !slices.ContainsFunc(dirs, func(d string) bool {
			rel, err := filepath.Rel(root, filepath.Clean(Expand(d)))
			return err == nil && filepath.IsLocal(rel)
		}) {
			continue
		}
		switch {
		case len(root) > longest:
			longest, best = len(root), []Project{p}
		case len(root) == longest:
			best = append(best, p)
		}
	}
	if len(best) != 1 {
		return Project{}, false
	}
	return best[0], true
}

// Root gives the workspace folder of a project as the user wrote it, or "".
func (s Settings) Root(p Project) string {
	return cmp.Or(s.Projects.Orca.Roots[p.StoreKey()], s.Project(p.Identifier).OrcaRoot)
}

// ReviewMode tells how a project reviews: "pr", "local" or "unknown". Auto looks at the workspace folder.
func (s Settings) ReviewMode(p Project) string {
	if m := s.Project(p.Identifier).Review.Mode; m != "" && m != "auto" {
		return m
	}
	mode, _ := Detect(s.Root(p))
	return cmp.Or(mode, "unknown")
}

// Expand puts the home folder in place of a ~ at the start of a path.
func Expand(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
	}
	return path
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ReviewRepos gives the git repos of a workspace folder: the folder itself, or its folders that are git repos.
func ReviewRepos(ctx context.Context, root string, bases map[string]string) []ProjectReviewRepo {
	out := []ProjectReviewRepo{}
	if root == "" {
		return out
	}
	path := Expand(root)
	git := proc.NewGit(proc.Local{})
	add := func(dir, folder string) {
		r := ProjectReviewRepo{Folder: folder, Base: bases[folder]}
		remote, err := git.Run(ctx, dir, "config", "--get", "remote.origin.url")
		if remote = strings.TrimSpace(remote); err == nil && gitremote.Host(remote) == "github.com" {
			r.Repo, _ = gitremote.ParseRemote(remote)
		}
		out = append(out, r)
	}
	if exists(filepath.Join(path, ".git")) {
		add(path, filepath.Base(path))
		return out
	}
	entries, _ := os.ReadDir(path) // sorted by name; a missing folder gives no repo
	for _, e := range entries {
		dir := filepath.Join(path, e.Name())
		if !strings.HasPrefix(e.Name(), ".") && exists(filepath.Join(dir, ".git")) {
			add(dir, e.Name())
		}
	}
	return out
}

// NoRoot tells how to set the workspace folder of a project.
const NoRoot = "Set the workspace folder in Project settings › Links, or run: oversire project links --root DIR."

// Detect tells what Auto sees in the workspace folder: pr, local, or "" when it cannot tell.
func Detect(root string) (mode, reason string) {
	path := Expand(root)
	switch {
	case root == "":
		return "", NoRoot
	case !exists(path):
		return "local", "The workspace folder is not on this Mac."
	case exists(filepath.Join(path, ".git")):
		return "pr", "The workspace folder is one git repo."
	}
	return "local", "The workspace folder holds many repos."
}

var linkPart = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// NormalLink gives the clean text of an org or an owner/repo link.
func NormalLink(s string) (string, bool) {
	g := strings.Trim(strings.TrimSpace(s), "/")
	parts := strings.Split(g, "/")
	for _, p := range parts {
		if !linkPart.MatchString(p) {
			return "", false
		}
	}
	return g, len(parts) <= 2
}

// EditProject changes the settings of one project and writes one project.settings_changed row. change gets the
// settings of the project and the folders of projects.orca.roots, and gives the names of the changed fields. No field
// gives no change and no row.
func (b *Book) EditProject(ctx context.Context, who event.Actor, identifier string, change func(project, roots map[string]any) ([]string, error)) error {
	key := strings.ToUpper(identifier)
	var fields []string
	_, watch, err := b.commit(who, Projects, func(old map[string]any) (map[string]any, error) {
		next, _ := DecodeObject(canon(old))
		all := Object(next, "settings")
		var err error
		if fields, err = change(Object(all, key), Object(Object(next, "orca"), "roots")); len(fields) == 0 {
			return old, err
		}
		return next, err
	})
	if err != nil || len(fields) == 0 {
		return err
	}
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{"project": identifier, "fields": fields})
	b.o.Rows.Add(ctx, event.Draft{
		ID:        fmt.Sprintf("settings:%s:%s:projects:%d", b.o.Machine, key, now.UnixNano()),
		At:        now,
		Kind:      KindProjectSettingsChanged,
		Project:   identifier,
		ActorType: who.Type,
		Actor:     who.Name,
		Via:       who.Via,
		Summary:   "Settings of " + identifier + " changed: " + strings.Join(fields, ", "),
		Payload:   payload,
	})
	for _, fn := range watch {
		fn([]Section{Projects})
	}
	return nil
}

// Object gives the object at key k of v. It makes the object when there is none.
func Object(v map[string]any, k string) map[string]any {
	o, ok := v[k].(map[string]any)
	if !ok {
		o = map[string]any{}
		v[k] = o
	}
	return o
}
