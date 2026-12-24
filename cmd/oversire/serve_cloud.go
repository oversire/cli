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
}

// serveCloud adds the sign-in, its actions and its routes, and gives it to the hints.
func (c *cli) serveCloud(d cloudServe) error {
	account, err := hub.NewAccount(hub.AccountOptions{
		Path:  filepath.Join(d.data, "cloud.json"),
		Vault: agentsecret.NewKeychain(proc.Local{}, d.goos, cloudService, filepath.Join(d.data, "cloud-secrets"), exec.LookPath),
		// A redirect can take a pairing code to another host.
		HTTP: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Home: d.home, Name: d.machine, Human: d.human, Rows: d.rows, Now: time.Now, Log: c.log,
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
			return live
		},
	})
	if err != nil {
		return err
	}
	d.acts.Add(account.Actions()...)
	d.srv.Handle(account.Routes()...)
	d.hints.account = account
	account.Watch(d.hints.restart)
	return nil
}
