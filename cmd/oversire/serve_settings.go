package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/fleet"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/code/catalog"
	"github.com/oversire/cli/internal/core/config"

	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

// homeSettings keeps the settings book of this machine (OVERSIRE-1253).
type homeSettings struct {
	log    *slog.Logger
	book   *settings.Book
	keeper *fleet.Keeper
	// serve sets these parts before the daemon runs.
	feedChanged func()
	desk        *vendors.Desk
}

// openSettings opens the book. A new book takes the values that the app has on this machine.
func (dm *daemon) openSettings(machine string, rows settings.Rows, keeper *fleet.Keeper) *homeSettings {
	book, err := settings.Open(settings.Options{Path: dm.paths.Settings(), Machine: machine, Rows: rows,
		Peers: peer.New(http.DefaultClient), Log: dm.log})
	if err != nil {
		dm.log.Warn("settings: the daemon keeps the file and refuses each change", "err", err)
	}
	h := &homeSettings{log: dm.log, book: book, keeper: keeper}
	// A daemon with a home override (a test or a second daemon) does not read the config of the app.
	app := ""
	if config.Home() == "" {
		app = filepath.Join(filepath.Dir(dm.paths.Dir), "config.json")
	}
	if err := book.ImportEngine(app); err != nil {
		dm.log.Warn("settings: import the AI engine", "err", err)
	}
	if err := book.ImportNotices(app); err != nil {
		dm.log.Warn("settings: import the notification settings", "err", err)
	}
	return h
}

// openCatalog makes the catalog book.
func (h *homeSettings) openCatalog(path string, put func(context.Context, json.RawMessage) error) *catalog.Book {
	return catalog.New(catalog.Options{Path: path, Vendors: h.desk, Settings: h.book,
		Capabilities: checks.Capabilities, Put: put, Log: h.log})
}

// changed tells the readers of the docs that the home has other settings or accounts, while the daemon owns.
func (h *homeSettings) changed() {
	if h.feedChanged != nil && h.keeper.Owns() {
		h.feedChanged()
	}
}

// dropAccount takes a removed tracker account out of the picked projects.
func (h *homeSettings) dropAccount(ctx context.Context, who event.Actor, id vendors.AccountID) error {
	if h.book.Unset() {
		return nil
	}
	_, err := h.book.Edit(ctx, who, settings.Projects, func(m map[string]any) error {
		for key, gone := range map[string]func(string) bool{
			"allOf":  func(v string) bool { return v == id.ID },
			"picked": func(v string) bool { return strings.HasPrefix(v, id.ID+"/") },
		} {
			if list, ok := m[key].([]any); ok {
				m[key] = slices.DeleteFunc(list, func(v any) bool { s, _ := v.(string); return gone(s) })
			}
		}
		return nil
	})
	return err
}

// accountPlan gives what the vendor accounts take from the settings and the catalog.
func accountPlan(s settings.Settings, c poll.Catalog) vendors.Plan {
	p := poll.PlanOf(s, c, nil, func(string) bool { return false })
	out := vendors.Plan{Owners: map[string][]string{}}
	for _, pr := range p.Projects {
		out.Links = append(out.Links, vendors.VendorProjectLink{Identifier: pr.Identifier, Account: pr.Ref.Account})
	}
	for _, r := range p.Repos {
		owner, _, _ := strings.Cut(r.Path, "/")
		out.Owners[owner] = append(out.Owners[owner], r.Path)
	}
	// An org with no repo yet has its accounts too.
	for _, org := range s.Repos.Orgs {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(out.Owners)), func(o string) bool { return strings.EqualFold(o, org) }) {
			out.Owners[org] = nil
		}
	}
	return out
}

// projectSources gives the parts of the daemon that the project actions read.
func (h *homeSettings) projectSources(cat *catalog.Book, shared *agents.Catalog, defs *agentaccount.Defs, reg *runtime.Registry) webserver.ProjectSources {
	var mu sync.Mutex
	branches := map[string]string{} // the default branch by owner/name, read one time
	return webserver.ProjectSources{
		Projects: func() []settings.Project {
			var out []settings.Project
			for _, p := range cat.Tracked() {
				out = append(out, p.Ref.SettingsProject(p.Identifier))
			}
			return out
		},
		Agents: func(ctx context.Context) []string {
			rt := h.book.Now().Projects.Runtime
			added := append(slices.Collect(maps.Keys(rt.Commands)), slices.Collect(maps.Keys(rt.Profiles))...)
			added = append(added, rt.Agent)
			views, err := shared.List()
			if err != nil {
				h.log.Warn("settings: list the shared agents", "err", err)
			}
			for _, v := range views {
				added = append(added, v.Def.Name)
			}
			// The Start menu of the app: the built-in CLIs, then the added agents.
			var base []string
			for _, harness := range agentwire.Harnesses() {
				if harness != agentwire.OpenCode2 && harness != agentwire.Fake && harness != agentwire.Native {
					base = append(base, string(harness))
				}
			}
			slices.Sort(added)
			menu := slices.Clone(base)
			for _, name := range added {
				if name != "" && name != "intake" && name != "*" && !slices.Contains(menu, name) {
					menu = append(menu, name)
				}
			}
			page, err := reg.Agents(ctx, orca.ID)
			if err != nil {
				return menu
			}
			var kinds []string
			for _, a := range page.Agents {
				// A kind that an agent of OverSire starts with a model is not listed two times.
				starts := slices.Contains(menu, a.ID) &&
					(!slices.Contains(base, a.ID) || len(agentwire.ModelArgs(agentwire.Harness(a.ID), "m", "")) > 0)
				if !starts {
					kinds = append(kinds, "orca:"+a.ID)
				}
			}
			slices.Sort(kinds)
			return append(menu, kinds...)
		},
		Accounts: func() []webserver.AccountLabel {
			views, err := defs.List()
			if err != nil {
				h.log.Warn("settings: list the agent accounts", "err", err)
			}
			var out []webserver.AccountLabel
			for _, v := range views {
				label := v.Def.DisplayLabel()
				if v.Def.Label != "" {
					label = "Claude · " + label
				}
				out = append(out, webserver.AccountLabel{ID: v.Def.ID, Label: label})
			}
			return out
		},
		Branch: func(ctx context.Context, repo string) string {
			mu.Lock()
			defer mu.Unlock()
			if branches[repo] != "" {
				return branches[repo]
			}
			for _, id := range h.desk.Accounts() {
				if h.desk.Layer(id) != vendors.LayerCodeHost {
					continue
				}
				p, err := h.desk.Provider(ctx, id)
				if err != nil {
					continue
				}
				if host, ok := p.(code.ChangeOpener); ok {
					branch, err := host.DefaultBranch(ctx, vendors.RepoRef{Account: id, Path: repo, URL: "https://github.com/" + repo})
					if err == nil {
						branches[repo] = branch
						return branch
					}
				}
			}
			return ""
		},
	}
}

// shareTargets gives the artifact service of the home the project targets of the settings, and sends them to each
// member.
func (h *homeSettings) shareTargets(svc *artifact.Service, syncer *fleet.Syncer) {
	changed := syncer.Share("/v1/artifact-targets", func() any { return svc.Targets() })
	apply := func() {
		if !syncer.Home() || !h.book.Usable() {
			return
		}
		targets := artifact.ArtifactTargets{Projects: map[string]string{}}
		for project, s := range h.book.Now().Projects.Settings {
			if t := s.ArtifactTarget(); t != "" {
				targets.Projects[project] = t
			}
		}
		if err := svc.SetTargets(targets); err != nil {
			h.log.Warn("settings: keep the artifact targets", "err", err)
		}
		changed()
	}
	apply()
	h.book.Watch(func(s []settings.Section) {
		if slices.Contains(s, settings.Projects) {
			apply()
		}
	})
}

// buildSettings builds the settings of the home.
func (dm *daemon) buildSettings(ctx context.Context, p *parts) error {
	cfg, capt, keeper := p.cfg, p.capt, p.keeper
	prefs := dm.openSettings(cfg.Machine(), capt, keeper)
	p.prefs = prefs
	return nil
}

// buildCatalog builds the catalog of the home.
func (dm *daemon) buildCatalog(ctx context.Context, p *parts) error {
	data, keeper, prefs, acts, feed, planMoved := p.data, p.keeper, p.prefs, p.acts, p.feed, p.planMoved
	p.cat = prefs.openCatalog(filepath.Join(data, "catalog.json"), func(ctx context.Context, body json.RawMessage) error {
		if !keeper.Owns() {
			return nil
		}
		err := feed.PutCatalog(ctx, body)
		planMoved()
		return err
	})
	acts.Add(p.cat.Actions()...)
	return nil
}

// watchSettings adds the watcher that sends a change of the settings to the parts.
func (dm *daemon) watchSettings(ctx context.Context, p *parts) error {
	prefs, planMoved := p.prefs, p.planMoved
	prefs.book.Watch(func(s []settings.Section) {
		prefs.changed()
		if slices.Contains(s, settings.Repos) || slices.Contains(s, settings.Projects) {
			p.cat.Publish(ctx)
		}
		planMoved()
	})
	return nil
}
