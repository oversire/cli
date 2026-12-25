package settings

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// ProjectSettings is one entry of projects.settings: the keys that the daemon reads.
type ProjectSettings struct {
	Icon           string            `json:"icon"`  // auto (the default), upload, tracker, letter, repo:o/r or org:o
	Color          string            `json:"color"` // #RRGGBB
	Hidden         bool              `json:"hidden"`
	Muted          bool              `json:"muted"`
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
func (r ReviewSettings) MergeMethod() wire.MergeMethod {
	return wire.MergeMethod(cmp.Or(r.Merge, "squash"))
}

// ArtifactTarget gives mac or claude:<name>. It gives "" for no target, which is This Mac.
func (p ProjectSettings) ArtifactTarget() string {
	if _, account, err := wire.ParseArtifactTarget(p.Artifacts); err != nil || p.Artifacts != "mac" && account == "" {
		return ""
	}
	return p.Artifacts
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
func (b *Book) EditProject(ctx context.Context, who server.Who, identifier string, change func(project, roots map[string]any) ([]string, error)) error {
	key := strings.ToUpper(identifier)
	var fields []string
	_, watch, err := b.commit(who, Projects, func(old map[string]any) (map[string]any, string, error) {
		next, _ := decodeObject(canon(old))
		all := object(next, "settings")
		var err error
		if fields, err = change(object(all, key), object(object(next, "orca"), "roots")); len(fields) == 0 {
			return old, "", err
		}
		return next, "", err
	})
	if err != nil || len(fields) == 0 {
		return err
	}
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{"project": identifier, "fields": fields})
	b.o.Rows.AddFor(ctx, wire.DaemonSession{}, wire.EventDraft{
		ID:        fmt.Sprintf("settings:%s:%s:projects:%d", b.o.Machine, key, now.UnixNano()),
		At:        now,
		Kind:      wire.KindProjectSettingsChanged,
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

// object gives the object at key k of v. It makes the object when there is none.
func object(v map[string]any, k string) map[string]any {
	o, ok := v[k].(map[string]any)
	if !ok {
		o = map[string]any{}
		v[k] = o
	}
	return o
}
