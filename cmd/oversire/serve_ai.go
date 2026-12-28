package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/usage"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/adapter/aiapi"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/ai"
	"github.com/oversire/cli/internal/checks/ci"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/aijobs"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/checks/finding"
	"github.com/oversire/cli/internal/flow/automation"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

const (
	aiService = "oversire.ai"
	readWait  = 30 * time.Second // for the read of a session on another machine
)

// aiServe is what the AI engine and its jobs need from the daemon (OVERSIRE-1186).
type aiServe struct {
	data, goos string
	db         *corestore.DB
	machine    func() string
	device     func() string // the writer of the store ops
	settings   *settings.Book
	oplog      *fleet.Records
	rows       *events.Store
	probe      *agentwire.Runtime
	accounts   *agentaccount.Ledger
	tokens     *vendors.Accounts
	poller     *poll.Poller
	jobs       *ci.VendorReader
	logs       *ci.Logs
	keeper     *fleet.Keeper
	acts       *webserver.ActionBook
	srv        *webserver.Server
}

// serveAI adds the AI engine, its actions and its route. It gives the cause job of a failed run, and what the
// other jobs of the daemon need.
func (dm *daemon) serveAI(ctx context.Context, d aiServe) (*ai.Client, ci.Causer, aijobs.Options) {
	client := ai.New(ctx, ai.Options{
		DB: d.db, Settings: d.settings,
		Vault: secret.NewKeychain(proc.Local{}, d.goos, aiService, filepath.Join(d.data, "ai-secrets"), exec.LookPath),
		// A redirect can take the key to another host.
		Key:   aiapi.New(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}),
		Start: d.probe, Limits: d.accounts, Usage: aiSpend{rows: d.rows, machine: d.machine}, Machine: d.machine, Now: time.Now, Log: dm.log,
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
	d.acts.Add(webserver.AIActions(client)...)
	d.srv.Handle(webserver.AIRoutes(client, d.machine)...)
	out := ai.NewOutputs(fleet.NewCollection[ai.AIOutput](d.oplog, "ai-outputs", d.device), time.Now)
	return client, ownedCause{aijobs.NewCause(client, out, d.jobs, d.logs, commitFiles{d.poller}), d.keeper},
		aijobs.Options{AI: client, Out: out, Settings: d.settings, Owns: d.keeper.Owns, Now: time.Now, Log: dm.log}
}

// aiSpend writes the cost of a call with the AI key as a usage row (ai.Usage).
type aiSpend struct {
	rows    *events.Store
	machine func() string
}

func (a aiSpend) AddSpend(ctx context.Context, s ai.Spend) error {
	_, err := a.rows.Usage().AppendUsage(ctx, []usage.TokenUsage{{ID: s.ID, At: s.At, Machine: a.machine(), Harness: s.Harness, Model: s.Model,
		Session: s.Session, Phase: usage.UsageOther, Item: s.Item,
		Tokens: usage.TokenCounts{Input: s.Input, Output: s.Output, CacheRead: s.CacheRead}}})
	return err
}

// jobsServe is what the jobs of the daemon read (OVERSIRE-1187).
type jobsServe struct {
	sessions sessionHost
	feed     *poll.Book
	plan     func() poll.Plan
	ci       *ci.Book
	oplog    *fleet.Records
	device   func() string
	explain  func(ctx context.Context, repo string, run checks.CIRun) error
	findings *finding.Store
	changed  func(checks.VerifyFinding)
	acts     *webserver.ActionBook
	board    *work.Board
	rows     *events.Store
}

// serveJobs adds the jobs of the daemon and their actions. The keeper runs both.
func (dm *daemon) serveJobs(o aijobs.Options, d jobsServe) (*aijobs.Runner, *aijobs.Status) {
	lanes := fleet.NewCollection[struct{ Entries []json.RawMessage }](d.oplog, "queue-lanes", d.device)
	facts := aijobs.Facts{
		Runs: func(since time.Time) []ci.HistoryRun {
			runs, err := d.ci.History(ci.HistoryQuery{Since: since})
			if err != nil {
				dm.log.Warn("ai: digest: runs", "err", err)
			}
			return runs
		},
		Sessions: d.sessions.all,
		Queued: func() (n int) {
			all, err := lanes.All()
			if err != nil {
				dm.log.Warn("ai: digest: queue", "err", err)
			}
			for _, l := range all {
				n += len(l.Entries)
			}
			return n
		},
		Intake: func() (n int) {
			refs, err := d.feed.ProjectRefs()
			if err != nil {
				dm.log.Warn("ai: digest: intake", "err", err)
			}
			for _, ref := range refs {
				p, _ := d.feed.Snapshot(ref.StoreKey())
				n += len(p.Intake)
			}
			return n
		},
	}
	stats := func(_ context.Context, days int) (current, previous checks.CITotals, since, until time.Time, err error) {
		st, err := d.ci.Stats(ci.StatsQuery{Days: days})
		return st.Current, st.Previous, st.Since, st.Until, err
	}
	findings := aijobs.NewFindings(o, d.findings, stats, d.changed)
	d.acts.Add(findings.Actions()...)
	status := aijobs.NewStatus(o, aijobs.World{Sessions: d.sessions.book, Others: d.sessions.others, History: d.sessions.history,
		Screen: d.sessions.screen, Board: d.board, Links: d.links, Rows: d.rows.Query})
	d.acts.Add(status.Actions()...)
	return aijobs.NewRunner(o, d.explain, aijobs.NewDigest(o, facts), findings), status
}

// itemWork gives for each item its pull requests and the latest run of each workflow, newest first.
func (d jobsServe) itemWork() map[string]automation.WorkState {
	plan := d.plan()
	out := map[string]automation.WorkState{}
	latest := map[[3]string]checks.CIRun{} // by item, repo and workflow
	for _, repo := range plan.Repos {
		links := plan.Links
		list, _ := d.feed.Changes(repo.Path)
		links.Changes = map[string][]code.ChangeRequest{repo.Path: list}
		for _, c := range list {
			key := links.OfChange(repo.Path, c)
			w := out[key]
			w.PRs = append(w.PRs, automation.PullRequest{Repo: repo.Path, ChangeRequest: c})
			out[key] = w
		}
		runs, _ := d.feed.Runs(repo.Path)
		for _, r := range runs {
			id := [3]string{links.OfRun(repo.Path, r.Linked()), repo.Path, cmp.Or(r.WorkflowName, r.Name)}
			if r.CreatedAt >= latest[id].CreatedAt {
				latest[id] = r
			}
		}
	}
	for id, r := range latest {
		w := out[id[0]]
		w.Runs = append(w.Runs, r)
		out[id[0]] = w
	}
	delete(out, "") // no item
	for _, w := range out {
		slices.SortFunc(w.Runs, func(a, b checks.CIRun) int {
			return cmp.Or(cmp.Compare(b.CreatedAt, a.CreatedAt), cmp.Compare(a.URL, b.URL))
		})
	}
	return out
}

// work gives the items with a session, with their runs and pull requests.
func (d jobsServe) work() map[string]automation.WorkState {
	items, out := d.itemWork(), map[string]automation.WorkState{}
	for key, s := range automation.SessionsByItem(d.sessions.all()) {
		w := items[key]
		w.Session = &s
		out[key] = w
	}
	return out
}

// links gives the words of the pull request and of the CI of an item.
func (d jobsServe) links(key string) (pr, ci string) {
	w := d.itemWork()[key]
	pr, ci = "none", "none"
	if len(w.PRs) > 0 {
		pr = fmt.Sprintf("#%d %s", w.PRs[0].Number, strings.ToLower(w.PRs[0].State))
	}
	for _, r := range w.Runs {
		switch {
		case r.Status != "completed":
			return pr, "Running"
		case r.Conclusion == "failure":
			ci = "Failed"
		case ci == "none":
			ci = "Passed"
		}
	}
	return pr, ci
}

// watched tells if a working or waiting session is on the item or on the branch of a run.
func (d jobsServe) watched(repo string, run checks.CIRun) bool {
	links := d.plan().Links
	busy := map[string]bool{}
	for _, s := range d.sessions.all() {
		if s.State != session.PhaseWorking && s.State != session.PhaseWaiting {
			continue
		}
		if s.Branch == run.HeadBranch && s.Branch != "" && s.Branch != "main" && s.Branch != "develop" {
			return true
		}
		if item, ok := session.ItemOf(s); ok {
			busy[item] = true
			links.Worktrees = append(links.Worktrees, code.Worktree{Branch: s.Branch, Item: item})
		}
	}
	if list, ok := d.feed.Changes(repo); ok {
		links.Changes = map[string][]code.ChangeRequest{repo: list}
	}
	return busy[links.OfRun(repo, run.Linked())]
}

// sessionHost reads the sessions of the machine that runs the sessions (the setting sessions).
type sessionHost struct {
	machine  string
	reg      *runtime.Registry
	book     *session.Book
	group    *fleet.Roster
	settings *settings.Book
	log      *slog.Logger
}

// remote gives the daemon of the sessions machine when that is another member of the group.
func (h sessionHost) remote() (daemonClient, bool) {
	base, token, ok := h.group.MemberEndpoint(h.settings.Now().Sessions.Sessions)
	return daemonClient{base: base, token: token, http: &http.Client{Timeout: 10 * time.Second}}, ok
}

func (h sessionHost) all() []session.DaemonSession {
	if _, ok := h.remote(); !ok {
		return h.book.All()
	}
	return h.others()
}

// others gives the sessions of the sessions machine when that is another machine.
func (h sessionHost) others() []session.DaemonSession {
	d, ok := h.remote()
	if !ok {
		return nil
	}
	list, err := d.Sessions(context.Background())
	if err != nil {
		h.log.Warn("ai: sessions of the sessions machine", "err", err)
	}
	return list
}

// read runs a read order of a session: on this machine, or through the daemon of its machine.
func (h sessionHost) read(ctx context.Context, s session.DaemonSession, p session.Payload) (session.WorkOrderResult, error) {
	var none session.WorkOrderResult
	if s.Machine == h.machine {
		if !h.reg.Has(s.Runtime) {
			return none, runtime.ErrUnsupported
		}
		res, err := h.reg.Do(ctx, s.Runtime, runtime.Order{}, p)
		if res == nil {
			return none, err
		}
		return *res, err
	}
	base, token, ok := h.group.MemberEndpoint(s.Machine)
	if !ok {
		return none, errors.New("No daemon of " + s.Machine + " is in the group.")
	}
	d := daemonClient{base: base, token: token, http: &http.Client{Timeout: 10 * time.Second}}
	return d.order(ctx, s, "status-"+app.RandomHex(8), p, readWait)
}

func (h sessionHost) history(ctx context.Context, s session.DaemonSession, b session.HistoryBudget) (session.SessionDigest, error) {
	res, err := h.read(ctx, s, session.HistoryPayload{Session: orderRef(s), Budget: &b})
	if err == nil && res.Digest == nil {
		err = errors.New("The session gave no history.")
	}
	if err != nil {
		return session.SessionDigest{}, err
	}
	return *res.Digest, nil
}

func (h sessionHost) screen(ctx context.Context, s session.DaemonSession) ([]string, error) {
	res, err := h.read(ctx, s, session.ReadPayload{Session: orderRef(s), Lines: 200})
	return res.Lines, err
}

// ownedCause is the cause job with the owner of the automatic work.
type ownedCause struct {
	*aijobs.Cause
	*fleet.Keeper
}

// commitFiles reads the files of a commit with the code host adapter of the poll.
type commitFiles struct{ poller *poll.Poller }

func (f commitFiles) CommitFiles(ctx context.Context, repo, sha string) ([]string, error) {
	host, _ := f.poller.Host(repo)
	r, ok := host.(code.CommitFileReader)
	if !ok {
		return nil, errors.New("No code host reads the files of " + repo + ".")
	}
	return r.CommitFiles(vendors.WithUser(ctx), host.RepoRef(repo), sha)
}

// buildAI builds the AI engine.
func (dm *daemon) buildAI(ctx context.Context, p *parts) error {
	cfg, data, probe, rows, goos, oplog := p.cfg, p.data, p.probe, p.rows, p.goos, p.oplog
	accLedger, device, keeper, prefs, srv, acts := p.accLedger, p.device, p.keeper, p.prefs, p.srv, p.acts
	vendorAccounts, ciLogs := p.vendorAccounts, p.ciLogs
	aiClient, cause, jobOptions := dm.serveAI(ctx, aiServe{data: data, goos: goos, db: p.dbs.core, machine: cfg.Machine, device: device, settings: prefs.book, oplog: oplog,
		rows: rows, probe: probe, accounts: accLedger, tokens: vendorAccounts, poller: p.poller, jobs: p.ciRead, logs: ciLogs,
		keeper: keeper, acts: acts, srv: srv})
	acts.Add(work.NewDrafts(p.board, jobOptions.AI).Actions()...)
	p.aiClient, p.cause, p.jobOptions = aiClient, cause, jobOptions
	return nil
}

// buildJobs builds the AI jobs.
func (dm *daemon) buildJobs(ctx context.Context, p *parts) error {
	cfg, pageSignals, reg, book, rows, ciFwd := p.cfg, p.pageSignals, p.reg, p.book, p.rows, p.ciFwd
	oplog, store, device, prefs, ciBook, srv := p.oplog, p.store, p.device, p.prefs, p.ciBook, p.srv
	acts, feed, starts, plan, findings, jobOptions := p.acts, p.feed, p.starts, p.plan, p.findings, p.jobOptions
	explainer := p.explainer
	findingNotify := func(checks.VerifyFinding) { pageSignals.Changed(webserver.SignalFindings) }
	jobsRead := jobsServe{sessions: sessionHost{machine: cfg.Machine(), reg: reg, book: book, group: store, settings: prefs.book, log: dm.log},
		feed: feed, plan: plan, ci: ciBook, oplog: oplog, device: device, explain: explainer.Auto, findings: findings, changed: findingNotify,
		acts: acts, board: p.board, rows: rows}
	srv.Handle(webserver.DigestRoutes(jobOptions, ciFwd.Wrap)...)
	var status *aijobs.Status
	p.jobs, status = dm.serveJobs(jobOptions, jobsRead)
	status.WithHooks(aijobs.Hooks{Send: starts.Send, Release: p.works.Release})
	p.findingNotify, p.jobsRead, p.status = findingNotify, jobsRead, status
	return nil
}
