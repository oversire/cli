package main

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/alerts"
	"github.com/oversire/cli/catalog"
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/hooks"
	"github.com/oversire/cli/internal/core/config"
	webstream "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/problems"
	"github.com/oversire/cli/projecticon"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/update"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/wire"
)

// webPrefs is what the settings pages of the web app need from the daemon (OVERSIRE-1318): the log, the problems
// and the looks of the projects.
type webPrefs struct {
	data     string
	cfg      config.Config
	srv      *server.Server
	signals  *webstream.Signals
	store    *group.Store
	home     *homeSettings
	catalog  *catalog.Book
	accounts *vendors.Accounts
	desk     *vendors.Desk
	poller   *poll.Poller
	cloud    *homeHints
	sync     *homestore.CloudSync
	owns     func() bool // this daemon owns the automatic work
	alerts   *alerts.Reporter
	updates  *update.Loop
	hooks    *hooks.Installer
	ai       *ai.Client
	forward  forwarder
	backup   func() string // the fault of the backup, or ""
}

// forwarder sends a route of a member to the home (ci.Forward).
type forwarder interface {
	Wrap(http.HandlerFunc) http.HandlerFunc
}

// serveWebPrefs adds the routes and gives the tasks, the problems and the icons.
func (c *cli) serveWebPrefs(ctx context.Context, d webPrefs) ([]named[func(context.Context) error], *problems.Set, *projecticon.Book) {
	self := d.cfg.Machine()
	isHome := func() bool { _, _, home := d.store.MirrorHome(); return home }
	if c.logBook != nil {
		if err := c.logBook.Keep(filepath.Join(d.data, "logs")); err != nil {
			c.log.Warn("logs: no file", "err", err)
		}
		d.srv.Handle(c.logBook.Routes(c.env("OVERSIRE_LOG_LEVEL") != "", c.saveLogLevel)...)
	}

	set := problems.NewSet(
		problems.Vendors(self, d.desk.Accounts, d.desk.State),
		problems.Polls(self, d.poller.Accounts),
		problems.Cloud(self, func() string {
			if l := d.cloud.live(); l.State == "error" {
				return l.Error
			}
			return ""
		}, func() string {
			s := d.sync.Status()
			if !d.owns() || s.State == "" || s.State == "ok" || s.State == "off" {
				return ""
			}
			_, home := d.store.Info()
			return s.Text(home)
		}),
		problems.Alerts(self, d.alerts.Status),
		problems.Update(self, d.updates.Status),
		problems.Hooks(self, d.hooks.Status),
		problems.AI(self, func() string {
			j := d.home.book.Now().AIJobs
			if !j.CIExplain && !j.Digest && !j.AgentChecks && !j.IntakeAgent && !j.SessionSummary || d.ai.Ready() {
				return ""
			}
			st := d.ai.State(ctx)
			if !st.Enabled {
				return ""
			}
			why := "No engine passed its test."
			if i := slices.IndexFunc(st.Engines, func(e ai.EngineState) bool { return e.ID == st.Engine }); i >= 0 && st.Engines[i].Why != "" {
				why = st.Engines[i].Why
			}
			return "The AI engine is not ready: " + why
		}),
		problems.Members(self, isHome, d.store.Members, time.Now),
		problems.Backup(self, d.backup),
	)
	d.srv.Handle(set.Routes()...)

	icons := projecticon.NewBook(projecticon.Options{
		Data: d.data, Projects: d.catalog.Tracked, Settings: d.home.book.Now, GitHub: c.cmds, Log: c.log,
		Hosts: func(ref wire.ProjectRef) (out []string) {
			for _, r := range d.accounts.List() {
				if r.Account != ref.Account {
					continue
				}
				for _, v := range []string{r.Values["host"], r.Values["server"]} {
					if v != "" && !strings.Contains(v, "://") {
						v = "https://" + v
					}
					if u, err := url.Parse(v); err == nil && u.Hostname() != "" {
						out = append(out, u.Hostname())
					}
				}
			}
			return out
		},
		Changed: func() { d.signals.Changed(webstream.SignalLooks) },
	})
	if isHome() {
		if err := icons.ImportUploads(filepath.Join(c.paths.Dir, "icons")); err != nil {
			c.log.Warn("project icons: import the uploads of the app", "err", err)
		}
	}
	d.srv.Handle(icons.Routes(d.forward.Wrap)...)
	d.home.book.Watch(func(s []settings.Section) {
		if slices.Contains(s, settings.Projects) {
			icons.Kick()
			d.signals.Changed(webstream.SignalLooks)
		}
	})
	return []named[func(context.Context) error]{{"problems", set.Run}, {"icons", icons.Run}}, set, icons
}

// saveLogLevel keeps the log level in the config.
func (c *cli) saveLogLevel(level string) error {
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		return err
	}
	cfg.Log = &config.LogConfig{Level: level}
	return c.paths.SaveConfig(cfg)
}
