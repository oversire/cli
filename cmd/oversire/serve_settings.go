package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/agentaccount"
	"github.com/oversire/cli/agents"
	"github.com/oversire/cli/artifact"
	"github.com/oversire/cli/capture"
	"github.com/oversire/cli/catalog"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/lease"
	"github.com/oversire/cli/mirror"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/runtime"
	"github.com/oversire/cli/runtime/orca"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/wire"
)

// homeSettings keeps the settings book of this machine and its doc in the mirror (OVERSIRE-1253).
type homeSettings struct {
	c       *cli
	book    *settings.Book
	mirrors *mirror.Store
	keeper  *lease.Keeper
	// The doc needs these parts. serve sets them before the first write.
	feed     *docs.Book
	desk     *vendors.Desk
	accounts *vendors.Accounts
	registry *provider.Registry
}

// openSettings opens the book. A new book takes the values that the app has on this machine.
func (c *cli) openSettings(machine string, rows settings.Rows, mirrors *mirror.Store, keeper *lease.Keeper) *homeSettings {
	book, err := settings.Open(settings.Options{Path: c.paths.Settings(), Machine: machine, Rows: rows,
		Peers: peer.New(http.DefaultClient), Log: c.log})
	if err != nil {
		c.log.Warn("settings: the daemon keeps the file and refuses each change", "err", err)
	}
	h := &homeSettings{c: c, book: book, mirrors: mirrors, keeper: keeper}
	if !book.Usable() {
		h.importDoc()
	}
	// A daemon with a home override (a test or a second daemon) does not read the config of the app.
	app := ""
	if config.Home() == "" {
		app = filepath.Join(filepath.Dir(c.paths.Dir), "config.json")
	}
	if err := book.ImportEngine(app); err != nil {
		c.log.Warn("settings: import the AI engine", "err", err)
	}
	if err := book.ImportNotices(app); err != nil {
		c.log.Warn("settings: import the notification settings", "err", err)
	}
	return h
}

// importDoc takes the settings doc that an app put in the mirror.
func (h *homeSettings) importDoc() {
	d, ok := h.mirrors.Doc(wire.MirrorSettings, "home")
	if !ok || d.Deleted {
		return
	}
	if _, err := h.book.Import(d.Body); err != nil {
		h.c.log.Warn("settings: import the doc of the app", "err", err)
	}
}

// openCatalog makes the catalog book. A book with no cache takes the lists of the last catalog doc.
func (h *homeSettings) openCatalog(path string, put func(context.Context, json.RawMessage) error) *catalog.Book {
	book := catalog.New(catalog.Options{Path: path, Vendors: h.desk, Settings: h.book, Put: put, Log: h.c.log})
	if d, ok := h.mirrors.Doc(wire.MirrorCatalog, "home"); ok && !d.Deleted {
		book.Import(d.Body)
	}
	return book
}

// write puts the settings doc in the mirror, while the daemon owns.
func (h *homeSettings) write(ctx context.Context) {
	if h.feed == nil || !h.keeper.Owns() {
		return
	}
	body := h.book.Doc(h.summaries(ctx))
	if body == nil {
		return
	}
	err := h.feed.PutSettings(ctx, body)
	if err != nil && !errors.Is(err, mirror.ErrAppReads) {
		h.c.log.Warn("settings: write the doc", "err", err)
	}
}

// dropAccount takes a removed tracker account out of the picked projects.
func (h *homeSettings) dropAccount(ctx context.Context, who server.Who, id wire.AccountID) error {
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
func accountPlan(s settings.Settings, c docs.Catalog) vendors.Plan {
	p := docs.PlanOf(s, c, nil, func(string) bool { return false })
	out := vendors.Plan{Owners: map[string][]string{}}
	for _, pr := range p.Projects {
		out.Links = append(out.Links, wire.VendorProjectLink{Identifier: pr.Identifier, Account: pr.Ref.Account})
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

// summaries gives one entry for each vendor with an account, as AccountSummary.list of the app.
func (h *homeSettings) summaries(ctx context.Context) []settings.AccountSummary {
	records := h.accounts.List()
	var out []settings.AccountSummary
	for _, layer := range []provider.Layer{provider.LayerTracker, provider.LayerCodeHost, provider.LayerCI} {
		for _, d := range h.registry.Descriptors(layer) {
			var ids, problems []string
			caps := []string{}
			for _, r := range records {
				if r.Account.Provider != d.ID {
					continue
				}
				ids = append(ids, r.Account.ID)
				if state, _, problem := h.desk.State(r.Account); state == "failed" {
					problems = append(problems, r.Account.ID+": "+problem)
				}
				if p, err := h.desk.Provider(ctx, r.Account); err == nil {
					for _, c := range provider.Capabilities(p) {
						caps = append(caps, string(c))
					}
				}
			}
			if len(ids) == 0 {
				continue
			}
			slices.Sort(caps)
			out = append(out, settings.AccountSummary{Kind: string(layer), Provider: d.ID, DisplayName: d.Name,
				Detail: strings.Join(ids, ", "), Status: cmp.Or(strings.Join(problems, " · "), "ok"), Features: slices.Compact(caps)})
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
				h.c.log.Warn("settings: list the shared agents", "err", err)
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
				h.c.log.Warn("settings: list the agent accounts", "err", err)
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
				if h.desk.Layer(id) != provider.LayerCodeHost {
					continue
				}
				p, err := h.desk.Provider(ctx, id)
				if err != nil {
					continue
				}
				if host, ok := p.(provider.ChangeOpener); ok {
					branch, err := host.DefaultBranch(ctx, wire.RepoRef{Account: id, Path: repo, URL: "https://github.com/" + repo})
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
func (h *homeSettings) shareTargets(svc *artifact.Service, syncer *group.Syncer) {
	changed := syncer.Share("/v1/artifact-targets", func() any { return svc.Targets() })
	apply := func() {
		if !syncer.Home() || !h.book.Usable() {
			return
		}
		targets := wire.ArtifactTargets{Projects: map[string]string{}}
		for project, s := range h.book.Now().Projects.Settings {
			if t := s.ArtifactTarget(); t != "" {
				targets.Projects[project] = t
			}
		}
		if err := svc.SetTargets(targets); err != nil {
			h.c.log.Warn("settings: keep the artifact targets", "err", err)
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

// settingsRows writes the row of a change of the settings. No session made it.
type settingsRows struct{ capt *capture.Writer }

func (r settingsRows) Add(ctx context.Context, d event.Draft) {
	r.capt.AddFor(ctx, wire.DaemonSession{}, d)
}

// buildSettings builds the settings of the home.
func (c *cli) buildSettings(ctx context.Context, p *parts) error {
	cfg, capt, mirrors, keeper := p.cfg, p.capt, p.mirrors, p.keeper
	prefs := c.openSettings(cfg.Machine(), settingsRows{capt}, mirrors, keeper)
	p.prefs = prefs
	return nil
}

// buildCatalog builds the catalog of the home.
func (c *cli) buildCatalog(ctx context.Context, p *parts) error {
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
func (c *cli) watchSettings(ctx context.Context, p *parts) error {
	prefs, planMoved := p.prefs, p.planMoved
	prefs.book.Watch(func(s []settings.Section) {
		prefs.write(ctx)
		if slices.Contains(s, settings.Repos) || slices.Contains(s, settings.Projects) {
			p.cat.Publish(ctx)
		}
		planMoved()
		p.auto.Wake()
	})
	return nil
}
