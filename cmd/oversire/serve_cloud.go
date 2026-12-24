package main

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agentsecret"
	"github.com/oversire/cli/hub"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/proc"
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
	accounts                   func() []wire.VendorAccountState // of the poll
	hints                      *homeHints
	acts                       *action.Book
	srv                        *server.Server
	store                      *homestore.OpLog
	owns                       func() bool // the daemon runs the automatic work (lease.Keeper.Owns)
}

// serveCloud adds the sign-in, its actions and its routes, and gives it to the hints and to the state sync.
func (c *cli) serveCloud(d cloudServe) (*homestore.CloudSync, error) {
	// A redirect can take a pairing code or a token to another host.
	client := &http.Client{Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var stateSync *homestore.CloudSync
	account, err := hub.NewAccount(hub.AccountOptions{
		Path:  filepath.Join(d.data, "cloud.json"),
		Vault: agentsecret.NewKeychain(proc.Local{}, d.goos, cloudService, filepath.Join(d.data, "cloud-secrets"), exec.LookPath),
		HTTP:  client,
		Home:  d.home, Name: d.machine, Human: d.human, Rows: d.rows, Now: time.Now, Log: c.log,
		Tracks: func() (repos, workspaces []string) {
			p := d.plan()
			for _, r := range p.Repos {
				repos = append(repos, r.Path)
			}
			for _, pr := range p.Projects {
				if a := pr.Ref.Account; a.Provider == "plane" && !slices.Contains(workspaces, a.ID) {
					workspaces = append(workspaces, a.ID)
				}
			}
			return repos, workspaces
		},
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
		return nil, err
	}
	stateSync = homestore.NewCloudSync(homestore.CloudOptions{Log: d.store, Path: filepath.Join(d.data, "cloud-sync.json"),
		Account: account.Client, HTTP: client, Now: time.Now, Logger: c.log})
	d.acts.Add(account.Actions()...)
	d.srv.Handle(account.Routes()...)
	d.hints.account = account
	d.hints.stored = stateSync.Kick
	account.Watch(d.hints.restart)
	account.Watch(stateSync.Kick)
	return stateSync, nil
}
