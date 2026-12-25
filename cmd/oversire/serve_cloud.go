package main

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/hub"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/server"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

const cloudService = "oversire.cloud"

// cloudServe is what the sign-in of this machine to OverSire Cloud needs from the daemon (OVERSIRE-1279).
type cloudServe struct {
	data, goos, machine, human string
	home                       func() (self bool, name string)
	rows                       hub.Appender
	plan                       func() poll.Plan
	hookPlan                   func() (poll.Plan, bool) // false: it is not complete, so no webhook changes
	unset                      func() bool              // there are no settings yet
	owns                       func() bool              // this daemon owns the automatic work (lease.Keeper.Owns)
	vendors                    hub.HookVendors
	accounts                   func() []wire.VendorAccountState // of the poll
	hints                      *homeHints
	acts                       *action.Book
	srv                        *server.Server
	store                      *homestore.OpLog
}

// serveCloud adds the sign-in, its actions and its routes, and gives it to the hints and to the state sync.
// It also makes the keeper of the webhooks.
func (c *cli) serveCloud(d cloudServe) (*homestore.CloudSync, *hub.Hooks, error) {
	// A redirect can take a pairing code or a token to another host.
	client := &http.Client{Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	follows := func(p poll.Plan) (repos, workspaces []string) {
		for _, r := range p.Repos {
			repos = append(repos, r.Path)
		}
		for _, pr := range p.Projects {
			if a := pr.Ref.Account; a.Provider == "plane" && !slices.Contains(workspaces, a.ID) {
				workspaces = append(workspaces, a.ID)
			}
		}
		return repos, workspaces
	}
	var stateSync *homestore.CloudSync
	account, err := hub.NewAccount(hub.AccountOptions{
		Path:  filepath.Join(d.data, "cloud.json"),
		Vault: secret.NewKeychain(proc.Local{}, d.goos, cloudService, filepath.Join(d.data, "cloud-secrets"), exec.LookPath),
		HTTP:  client,
		Home:  d.home, Name: d.machine, Human: d.human, Rows: d.rows, Now: time.Now, Log: c.log,
		Tracks: func() (repos, workspaces []string) { return follows(d.plan()) },
		Status: func() hub.Live {
			live := d.hints.live()
			for _, s := range d.accounts() {
				if s.PolledAt != nil && s.PolledAt.After(live.LastPoll) {
					live.LastPoll = *s.PolledAt
				}
			}
			if s := stateSync.Status(); d.owns() && s.State != "" {
				_, home := d.home()
				live.Sync, live.SyncText = s, s.Text(home)
			}
			return live
		},
	})
	if err != nil {
		return nil, nil, err
	}
	stateSync = homestore.NewCloudSync(homestore.CloudOptions{Log: d.store, Path: filepath.Join(d.data, "cloud-sync.json"),
		Account: account.Client, HTTP: client, Now: time.Now, Logger: c.log})
	d.acts.Add(account.Actions()...)
	d.srv.Handle(account.Routes()...)
	d.hints.account = account
	d.hints.stored = stateSync.Kick
	account.Watch(d.hints.restart)
	account.Watch(stateSync.Kick)
	hooks := hub.NewHooks(hub.HooksOptions{Account: account, Owns: d.owns, Unset: d.unset, Vendors: d.vendors,
		Plan: func() (hub.HookPlan, bool) {
			p, ok := d.hookPlan()
			repos, workspaces := follows(p)
			return hub.HookPlan{Repos: repos, Workspaces: workspaces}, ok
		},
		Now: time.Now, Log: c.log})
	d.acts.Add(hooks.Actions()...)
	return stateSync, hooks, nil
}
