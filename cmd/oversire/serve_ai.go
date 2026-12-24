package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	"github.com/oversire/cli/group"
	"github.com/oversire/cli/lease"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/proc"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/sessions"
	"github.com/oversire/cli/settings"
	homestore "github.com/oversire/cli/store"
	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/vendors"
	"github.com/oversire/cli/verify/finding"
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

// serveAI adds the AI engine, its actions and its route. It gives the cause job of a failed run, and what the
// other jobs of the daemon need.
func (c *cli) serveAI(d aiServe) (ci.Causer, aijobs.Options) {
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
	return ownedCause{aijobs.NewCause(client, out, d.jobs, d.logs, commitFiles{d.poller}), d.keeper},
		aijobs.Options{AI: client, Out: out, Settings: d.settings, Owns: d.keeper.Owns, Now: time.Now, Log: c.log}
}

// jobsServe is what the jobs of the daemon read (OVERSIRE-1187).
type jobsServe struct {
	sessions sessionHost
	feed     *docs.Book
	plan     func() poll.Plan
	ci       *ci.Book
	oplog    *homestore.OpLog
	device   func() string
	explain  func(ctx context.Context, repo string, run wire.CIRun) error
	findings *finding.Store
	changed  func(wire.VerifyFinding)
	acts     *action.Book
}

// serveJobs adds the jobs of the daemon and their actions. The keeper runs the runner.
func (c *cli) serveJobs(o aijobs.Options, d jobsServe) *aijobs.Runner {
	lanes := homestore.NewCollection[struct{ Entries []json.RawMessage }](d.oplog, "queue-lanes", d.device)
	facts := aijobs.Facts{
		Runs: func(since time.Time) []ci.HistoryRun {
			runs, err := d.ci.History(ci.HistoryQuery{Since: since})
			if err != nil {
				c.log.Warn("ai: digest: runs", "err", err)
			}
			return runs
		},
		Sessions: d.sessions.all,
		Queued: func() (n int) {
			all, err := lanes.All()
			if err != nil {
				c.log.Warn("ai: digest: queue", "err", err)
			}
			for _, l := range all {
				n += len(l.Entries)
			}
			return n
		},
		Intake: func() (n int) {
			refs, err := d.feed.ProjectRefs()
			if err != nil {
				c.log.Warn("ai: digest: intake", "err", err)
			}
			for _, ref := range refs {
				p, _ := d.feed.Snapshot(ref.StoreKey())
				n += len(p.Intake)
			}
			return n
		},
	}
	stats := func(_ context.Context, days int) (current, previous wire.CITotals, since, until time.Time, err error) {
		st, err := d.ci.Stats(ci.StatsQuery{Days: days})
		return st.Current, st.Previous, st.Since, st.Until, err
	}
	findings := aijobs.NewFindings(o, d.findings, stats, d.changed)
	d.acts.Add(findings.Actions()...)
	return aijobs.NewRunner(o, d.explain, aijobs.NewDigest(o, facts), findings)
}

// watched tells if a working or waiting session is on the item or on the branch of a run.
func (d jobsServe) watched(repo string, run wire.CIRun) bool {
	links := d.plan().Links
	busy := map[string]bool{}
	for _, s := range d.sessions.all() {
		if s.State != wire.PhaseWorking && s.State != wire.PhaseWaiting {
			continue
		}
		if s.Branch == run.HeadBranch && s.Branch != "" && s.Branch != "main" && s.Branch != "develop" {
			return true
		}
		if item, ok := ticket.ItemOf(s); ok {
			busy[item] = true
			links.Worktrees = append(links.Worktrees, poll.Worktree{Branch: s.Branch, Item: item})
		}
	}
	if list, ok := d.feed.Changes(repo); ok {
		links.Changes = map[string][]provider.ChangeRequest{repo: list}
	}
	return busy[links.OfRun(repo, run)]
}

// sessionHost reads the sessions of the machine that runs the sessions (the setting sessions).
type sessionHost struct {
	book     *sessions.Book
	group    *group.Store
	settings *settings.Book
	log      *slog.Logger
}

// remote gives the daemon of the sessions machine when that is another member of the group.
func (h sessionHost) remote() (daemonClient, bool) {
	base, token, ok := h.group.MemberEndpoint(h.settings.Now().Sessions.Sessions)
	return daemonClient{base: base, token: token, http: &http.Client{Timeout: 10 * time.Second}}, ok
}

func (h sessionHost) all() []wire.DaemonSession {
	d, ok := h.remote()
	if !ok {
		return h.book.All()
	}
	list, err := d.Sessions(context.Background())
	if err != nil {
		h.log.Warn("ai: sessions of the sessions machine", "err", err)
	}
	return list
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
