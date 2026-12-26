package main

import (
	"cmp"
	"context"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/adapter/zaiquota"
	"github.com/oversire/cli/internal/agent/accountimport"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/agent/agentsecret"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/flow/pace"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage/prices"
)

// addAgentActions adds the actions of the agents, the accounts, the limits, the prices and the time ties.
func addAgentActions(acts *action.Book, self func() string, catalog *agents.Catalog, defs *agentaccount.Defs, desk *agentaccount.Desk,
	ledger *agentaccount.Ledger, imports *accountimport.Importer, book *prices.Book, ties *webserver.UsageRoutes) {
	acts.Add(webserver.AgentActions(catalog, self)...)
	acts.Add(webserver.AgentAccountActions(defs, desk, ledger)...)
	acts.Add(webserver.AgentImportActions(imports)...)
	acts.Add(webserver.PriceActions(book)...)
	acts.Add(ties.Actions()...)
}

// buildLogins builds the agent logins of this machine, the account book and the linker of the sessions.
func (c *cli) buildLogins(ctx context.Context, p *parts) error {
	cfg, local, probe, book, sessionRows, watch := p.cfg, p.local, p.probe, p.book, p.sessionRows, p.watch
	// The agent accounts of this machine. The tap must be in before the Boot of the visor runtime.
	logins := local.AccountLogins(probe)
	if logins != nil {
		local.OnVisorEvent(logins.Tap)
	}
	zai := zaiquota.New(nil)
	var bookLogins agentaccount.Logins
	if logins != nil {
		bookLogins = agentaccount.NewZAILogins(logins, zai, agentaccount.OpenCodeAuthFile())
	}
	accBook := agentaccount.NewBook(agentaccount.BookOptions{Machine: cfg.Machine(), Logins: bookLogins, Sessions: agentSessions{book}, Log: c.log})
	linker := agentaccount.NewLinker(agentSessions{book}, accBook, local.SessionAccounts(), c.log)
	book.OnSend(func(s session.DaemonSession, action string, at time.Time) {
		sessionRows.OnSend(s, action, at)
		watch.OnSession(s, action, at)
		linker.Kick()
	})
	p.logins, p.zai, p.accBook, p.linker = logins, zai, accBook, linker
	return nil
}

// buildAgents builds the agent secrets, the account ledger and desk, the pace book and the agent catalog.
func (c *cli) buildAgents(ctx context.Context, p *parts) error {
	cfg, data, probe, runner, book, capt := p.cfg, p.data, p.probe, p.runner, p.book, p.capt
	accBook, linker, logins, zai, goos := p.accBook, p.linker, p.logins, p.zai, p.goos
	oplog, store := p.oplog, p.store
	// The agent secrets live on home. A daemon that is not home forwards the key routes and resolves through home.
	secretValues, err := agentsecret.NewStore(secret.NewKeychain(proc.Local{}, goos, agentsecret.Service, filepath.Join(data, "agent-secrets"), exec.LookPath),
		filepath.Join(data, "agent-secrets.json"), time.Now)
	if err != nil {
		return err
	}
	secretHome := agentsecret.NewHome(secretValues, store, oplog, capt, time.Now)
	secretHome.Log = c.log
	// A call of the accounts to a different daemon waits for this long.
	accPeer := peer.New(&http.Client{Timeout: 20 * time.Second})
	accLedger, err := agentaccount.OpenLedger(agentaccount.LedgerOptions{Path: filepath.Join(data, "agent-accounts.json"), Machine: cfg.Machine,
		Members: func() []string {
			ms := store.Members()
			if ms == nil {
				return nil
			}
			names := make([]string, 0, len(ms))
			for _, m := range ms {
				names = append(names, m.Machine)
			}
			return names
		}, Events: capt, Remote: accPeer, Log: c.log})
	if err != nil {
		return err
	}
	// The pace of the agent accounts (OVERSIRE-1144). The settings and the last states are on home only.
	paceSettings := pace.NewStore(c.paths.Pace(), time.Now)
	paceBook, err := pace.NewBook(pace.BookOptions{Settings: paceSettings, Accounts: accLedger, Events: capt,
		StatePath: filepath.Join(data, "pace-state.json"), Machine: cfg.Machine})
	if err != nil {
		return err
	}
	accSecrets := agentaccount.NewSecretReader(secretValues, probe, logins, cfg.Machine, filepath.Join(data, "agent-accounts", "probe"), time.Now)
	accSecrets.Log = c.log
	secretHome.OnChange = accSecrets.Kick
	if _, _, self := store.HomeEndpoint(); self {
		go func() {
			if _, err := secretHome.Backfill(ctx); err != nil {
				c.log.Warn("agent secrets: backfill", "err", err)
			}
		}()
	}
	accOutbox := agentaccount.NewOutbox(accBook, accLedger, store, accPeer, c.log)
	// The user name of an ack or a levels change. It has no email.
	userName, _, _ := c.cmds.Run(ctx, "git", []string{"config", "--global", "user.name"}, nil)
	human := strings.TrimSpace(string(userName))
	accDesk := agentaccount.NewDesk(accBook, accLedger, accSecrets, store, accPeer, func() string { return human })
	accDesk.Log = c.log
	// The writer of the store ops of this daemon is its own device.
	device := func() string { return cmp.Or(store.SelfDevice(), store.Self().Machine) }
	selfMachine := func() string { return store.Self().Machine }
	accDefs := agentaccount.NewDefs(oplog, secretValues, accLedger, capt, device, time.Now).WithChecks(accSecrets, accDesk, selfMachine)
	accLedger.SetDefined(accDefs)
	accSecrets.WithDefs(accDefs).WithQuotas(zai)
	// A launch and a test of an agent wait for home for this long.
	homePeer := peer.New(&http.Client{Timeout: 15 * time.Second})
	agentCatalog := agents.NewCatalog(oplog, accDefs, capt, device, time.Now).WithSessions(agentSessions{book}).
		WithTests(agentStarter{runner, book}, store, homePeer, linker.Kick)
	secretEnv := agentsecret.NewEnv(store, secretHome, homePeer)
	secretEnv.Log = c.log
	runner.WithEnv(launchEnv{secretEnv})
	p.secretHome, p.accLedger, p.paceSettings, p.paceBook, p.accSecrets, p.accOutbox = secretHome, accLedger, paceSettings, paceBook, accSecrets, accOutbox
	p.accDesk, p.device, p.selfMachine, p.accDefs, p.agentCatalog = accDesk, device, selfMachine, accDefs, agentCatalog
	return nil
}
