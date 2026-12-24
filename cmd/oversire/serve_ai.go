package main

import (
	"context"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/agentaccount"
	"github.com/oversire/cli/agentsecret"
	"github.com/oversire/cli/ai"
	"github.com/oversire/cli/aijobs"
	"github.com/oversire/cli/ci"
	"github.com/oversire/cli/events"
	"github.com/oversire/cli/lease"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/settings"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/wire"
)

const aiService = "oversire.ai"

// aiServe is what the AI engine and its jobs need from the daemon (OVERSIRE-1186).
type aiServe struct {
	data, goos string
	machine    func() string
	device     func() string // the writer of the store ops
	settings   *settings.Book
	oplog      *homestore.OpLog
	rows       *events.Store
	probe      *agentwire.Runtime
	accounts   *agentaccount.Ledger
	tokens     *vendors.Accounts
	poller     *poll.Poller
	jobs       *poll.Reader
	logs       *ci.Logs
	keeper     *lease.Keeper
	acts       *action.Book
	srv        *server.Server
}

// serveAI adds the AI engine, its actions and its route, and gives the cause job of a failed run.
func (c *cli) serveAI(d aiServe) ci.Causer {
	client := ai.New(ai.Options{
		Path: filepath.Join(d.data, "ai.json"), Settings: d.settings,
		Vault: agentsecret.NewKeychain(proc.Local{}, d.goos, aiService, filepath.Join(d.data, "ai-secrets"), exec.LookPath),
		// A redirect can take the key to another host.
		HTTP:  &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Start: d.probe, Limits: d.accounts, Usage: d.rows, Machine: d.machine, Now: time.Now, Log: c.log,
		Secrets: func() []string {
			var out []string
			for _, r := range d.tokens.List() {
				if token, err := d.tokens.Token(context.Background(), r.Account); err == nil {
					out = append(out, token)
				}
			}
			return out
		},
		Sleep: func(ctx context.Context, wait time.Duration) error {
			select {
			case <-time.After(wait):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})
	d.acts.Add(client.Actions()...)
	d.srv.Handle(client.Routes()...)
	out := ai.NewOutputs(homestore.NewCollection[wire.AIOutput](d.oplog, "ai-outputs", d.device), time.Now)
	return ownedCause{aijobs.NewCause(client, out, d.jobs, d.logs, commitFiles{d.poller}), d.keeper}
}

// ownedCause is the cause job with the owner of the automatic work.
type ownedCause struct {
	*aijobs.Cause
	*lease.Keeper
}

// commitFiles reads the files of a commit with the code host adapter of the poll.
type commitFiles struct{ poller *poll.Poller }

func (f commitFiles) CommitFiles(ctx context.Context, repo, sha string) ([]string, error) {
	host, _ := f.poller.Host(repo)
	r, ok := host.(provider.CommitFileReader)
	if !ok {
		return nil, errors.New("No code host reads the files of " + repo + ".")
	}
	return r.CommitFiles(provider.WithUser(ctx), host.RepoRef(repo), sha)
}
