package poll_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/code"
	codereview "github.com/oversire/cli/internal/code/review"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/poll"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// pullHost is the fake code host that keeps the writes and can fail or hold one.
type pullHost struct {
	*adaptertest.FakeCodeHost
	sent    []string
	deleted []string
	perform error
	open    error
	entered chan struct{} // gets a value when Perform starts
	release chan struct{} // Perform waits for it
}

func (h *pullHost) Perform(ctx context.Context, c code.ChangeRef, a code.ChangeAction) error {
	h.sent = append(h.sent, strings.TrimSpace(fmt.Sprintf("%s #%d %s %s %s", a.Type, c.Number, a.Method, a.HeadSHA, a.Body)))
	if h.entered != nil {
		h.entered <- struct{}{}
		<-h.release
	}
	if h.perform != nil {
		return h.perform
	}
	return h.FakeCodeHost.Perform(ctx, c, a)
}

func (h *pullHost) OpenChange(ctx context.Context, r vendors.RepoRef, d code.ChangeDraft) (code.ChangeRequest, error) {
	if h.open != nil {
		return code.ChangeRequest{}, h.open
	}
	return h.FakeCodeHost.OpenChange(ctx, r, d)
}

func (h *pullHost) DeleteBranch(_ context.Context, _ vendors.RepoRef, name string) error {
	h.deleted = append(h.deleted, name)
	return nil
}

type pullVendors struct {
	tracker source.Tracker
	host    *pullHost
}

// flakyTracker fails the next write of an item when fail is set.
type flakyTracker struct {
	*adaptertest.FakeTracker
	fail atomic.Bool
}

func (f *flakyTracker) Update(ctx context.Context, ref vendors.ItemRef, p source.ItemPatch) error {
	if f.fail.CompareAndSwap(true, false) {
		return errors.New("The tracker does not answer.")
	}
	return f.FakeTracker.Update(ctx, ref, p)
}

func (v pullVendors) Provider(_ context.Context, id vendors.AccountID) (vendors.Adapter, error) {
	if id.Provider == "github" {
		return v.host, nil
	}
	return v.tracker, nil
}

func (pullVendors) Name(vendor string) string   { return vendor }
func (pullVendors) Emitted(string, string) bool { return false }

// pullRows keeps the event rows.
type pullRows struct {
	mu  sync.Mutex
	got []event.Draft
}

func (w *pullRows) Append(_ context.Context, ds []event.Draft) ([]event.Record, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.got = append(w.got, ds...)
	return nil, nil
}

type pulls struct {
	t        *testing.T
	book     *webserver.ActionBook
	docs     *poll.Book
	tracker  *adaptertest.FakeTracker
	flaky    *flakyTracker
	board    *work.Board
	settings *settings.Book
	host     *pullHost
	rows     *pullRows
	writer   *session.Writer
	listed   []codereview.ReviewPR
	log      []string // the landings and the reads, in order
}

// pullSettings are the settings of one test: the pull request rights of an agent and the review settings of the projects
// FAKE (linked to fake/app) and OPS (linked to the owner fake).
type pullSettings struct{ rights, fake, ops string }

func newPulls(t *testing.T, s pullSettings) *pulls {
	t.Helper()
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	or := func(v string) string {
		if v == "" {
			return "{}"
		}
		return v
	}
	path, rights := filepath.Join(dir, "settings.json"), "" // no rights: the defaults
	if s.rights != "" {
		rights = `{"pr":` + s.rights + `}`
	}
	must(os.WriteFile(path, fmt.Appendf(nil, `{"v":1,"sections":{"repos":{"value":{"repos":["fake/app"],"orgs":[]}},"agents":{"value":%s},
		"projects":{"value":{"settings":{"FAKE":{"github":["fake/app"],"categories":{"doing":"review"},"review":%s},
		"OPS":{"github":["fake"],"review":%s}}}}}}`, or(rights), or(s.fake), or(s.ops)), 0o600))
	set, err := settings.Open(settings.Options{Path: path, Machine: "mbp"})
	must(err)
	m, err := corestore.Open(context.Background(), filepath.Join(dir, "telemetry.db"))
	must(err)
	t.Cleanup(func() { m.Close() })
	oplog := fleettest.Records(t, dir, webserver.RecordShapes(), time.Now)

	p := &pulls{t: t, tracker: adaptertest.NewFakeTracker(), host: &pullHost{FakeCodeHost: adaptertest.NewFakeCodeHost()}, rows: &pullRows{}}
	p.docs = poll.NewBook(poll.BookConfig{DB: m, Now: time.Now})
	p.loadItems()
	must(p.docs.PutCatalog(ctx, json.RawMessage(`{"repos":{"user":"me","owners":[]}}`)))
	p.load()

	p.writer = session.NewWriter(p.rows, nil, nil, "mbp", "user@example.com", nil)
	p.flaky, p.settings = &flakyTracker{FakeTracker: p.tracker}, set
	board := work.NewBoard(work.Options{Docs: p.docs, Vendors: pullVendors{p.flaky, p.host}, Settings: set, Store: oplog, Rows: p.writer,
		Machine: func() string { return "mbp" },
		Refresh: func(_ context.Context, r vendors.VendorRefresh) (vendors.VendorRefreshAnswer, error) {
			if len(r.Repos) > 0 {
				p.log = append(p.log, "read "+strings.Join(r.Repos, " "))
			}
			return vendors.VendorRefreshAnswer{}, nil
		}})
	p.board = board
	p.book = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp"})
	p.book.Add(work.NewItemWrites(board, work.NewRelations(board, m)).Actions()...)
	p.book.Add(webserver.Action{ID: "run.list", Title: "Runs", Help: "Runs.", Kind: webserver.ActionRead, Command: "ci ls",
		Run: func(context.Context, webserver.Call) (webserver.Answer, error) {
			return webserver.Answer{Data: map[string]any{"runs": []map[string]any{
				{"id": "3", "workflow": "test"}, {"id": "2", "workflow": "test"}, {"id": "1", "workflow": "lint"}}}}, nil
		}})
	changes := codereview.NewChanges(codereview.ChangeOptions{Board: board, Docs: p.docs, Settings: set, Acts: p.book,
		ItemOf: func(_ string, c code.ChangeRequest) string { return c.HeadRefName },
		Listed: func(context.Context, string) []codereview.ReviewPR { return p.listed },
		Landed: func(_ context.Context, key string, pr codereview.ReviewPR, caller *session.MergeCaller) (codereview.LandResult, error) {
			session := ""
			if caller != nil {
				session = caller.Session
			}
			p.log = append(p.log, fmt.Sprintf("landed %s %s/%s#%d %s %s %d rows, caller %q", key, pr.Repo, pr.Folder, pr.Number,
				pr.State, pr.HeadSHA, len(p.written()), session))
			return codereview.LandResult{Key: key, Merged: true, Done: true}, nil
		}})
	p.book.Add(changes.Actions()...)
	return p
}

// loadItems puts the items of the tracker into the docs, as a poll does.
func (p *pulls) loadItems() {
	p.t.Helper()
	ctx := p.t.Context()
	projects, err := p.tracker.Projects(ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	statuses, _ := p.tracker.Statuses(ctx, projects[0].Ref)
	items, _ := p.tracker.Items(ctx, projects[0].Ref, time.Time{}, 100)
	index, _ := p.tracker.Index(ctx, projects[0].Ref)
	if err := p.docs.PutProject(ctx, source.TrackerRead{Summary: projects[0], StatusOptions: statuses, Items: items, Index: index, FetchedAt: time.Now()}, nil); err != nil {
		p.t.Fatal(err)
	}
}

// load puts the open pull requests of the code host into the docs, as a poll does.
func (p *pulls) load() {
	p.t.Helper()
	list, err := p.host.Changes(p.t.Context(), vendors.RepoRef{}, code.ChangeFilter{IncludeDrafts: true})
	if err == nil {
		err = p.docs.PutChanges(p.t.Context(), "fake/app", list, nil)
	}
	if err != nil {
		p.t.Fatal(err)
	}
}

// written gives the rows as id, item, actor and summary. The id of a row of the daemon has no time.
func (p *pulls) written() []string {
	p.writer.Flush(p.t.Context())
	p.rows.mu.Lock()
	defer p.rows.mu.Unlock()
	if err := adaptertest.EventRows(p.rows.got); err != nil {
		p.t.Error(err)
	}
	out := []string{}
	for _, d := range p.rows.got {
		id := d.ID
		if strings.HasPrefix(id, "app:") {
			id = d.Kind
		}
		out = append(out, fmt.Sprintf("%s %s %s: %s", id, d.Item, d.ActorType, d.Summary))
	}
	return out
}

func (p *pulls) run(ctx context.Context, id, args, agent string) (coreapp.AppCallResult, error) {
	return p.book.Command(ctx, event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}, id, coreapp.ActionRequest{Args: json.RawMessage(args), Agent: agent})
}

const (
	callOK     = coreapp.AppCallOK
	callNo     = coreapp.AppCallNotAllowed
	callFailed = coreapp.AppCallFailed
	pr1        = `{"repo":"fake/app","number":1}`
	prText     = `{"repo":"fake/app","number":1,"body":"Good."}`
)

func may(right string) string {
	return "Agents may not " + right + ". Turn it on in Settings › Agents › Pull requests."
}

const noShip = "This project does not let an agent merge. A person merges fake/app#1 on GitHub."

func TestChanges(t *testing.T) {
	const allRights = `{"comment":true,"review":true,"merge":true,"close":true,"deleteBranch":true}`
	const noRights = `{"comment":false,"review":false,"merge":false,"close":false,"deleteBranch":false}`
	const off = `{"shipMerges":false}`
	closed := func(p *pulls) {
		list, _ := p.host.Changes(p.t.Context(), vendors.RepoRef{}, code.ChangeFilter{})
		list[0].State = "CLOSED"
		if err := p.docs.PutChanges(p.t.Context(), "fake/app", list, nil); err != nil {
			p.t.Fatal(err)
		}
	}
	merged := func(p *pulls) {
		list, _ := p.host.Changes(p.t.Context(), vendors.RepoRef{}, code.ChangeFilter{})
		list[0].State, list[0].UpdatedAt = "MERGED", time.Now().Format(time.RFC3339)
		if err := p.docs.PutChanges(p.t.Context(), "fake/app", nil, list[:1]); err != nil {
			p.t.Fatal(err)
		}
	}
	unloaded := func(p *pulls) {
		if err := p.docs.PutChanges(p.t.Context(), "fake/app", nil, nil); err != nil {
			p.t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, id, args, agent string
		set                   pullSettings
		before                func(*pulls)
		status                coreapp.AppCallStatus
		summary, data         string // data: a part of the JSON
		sent, rows            []string
		reads                 int
	}{
		{name: "list", id: "pr.list", args: `{"mine":true,"state":"open"}`, status: callOK, summary: "1 PR.",
			data: `"head":"FAKE-1","base":"main","draft":false,"author":"me","mine":true,"updatedAt":"2026-10-01T10:00:01Z","headSha":"abc1234","item":"FAKE-1","additions":3,"deletions":1}`},
		{name: "list of the others", id: "pr.list", args: `{"mine":false}`, status: callOK, summary: "0 PRs.", data: `{"prs":[],"total":0}`},
		{name: "list the merged ones", id: "pr.list", args: `{"state":"merged"}`, before: merged, status: callOK, summary: "1 PR.",
			data: `"state":"MERGED"`},
		{name: "a merged one is no review request", id: "pr.list", args: `{"mine":false}`, before: merged, status: callOK, summary: "0 PRs."},
		{name: "get a merged one", id: "pr.get", args: pr1, before: merged, status: callOK, summary: "fake/app#1 Add the fake (merged)."},
		{name: "get", id: "pr.get", args: pr1, status: callOK, summary: "fake/app#1 Add the fake (open).",
			data: `"runs":[{"id":"3","workflow":"test"},{"id":"1","workflow":"lint"}]`},
		{name: "get a pull request that is not loaded", id: "pr.get", args: `{"repo":"fake/app","number":9}`, status: callNo,
			summary: "OverSire has no loaded PR fake/app#9."},

		{name: "approve", id: "pr.approve", args: pr1, status: callOK, summary: "fake/app#1 is approved.", sent: []string{"approve #1"}, reads: 1},
		{name: "approve with no right", id: "pr.approve", args: pr1, agent: "claude", status: callNo, summary: may("review pull requests")},
		{name: "approve with the right", id: "pr.approve", args: prText, agent: "claude", set: pullSettings{rights: allRights}, status: callOK,
			summary: "fake/app#1 is approved.", sent: []string{"approve #1   Good."}, reads: 1},
		{name: "request changes", id: "pr.requestChanges", args: prText, status: callOK, summary: "Changes are requested on fake/app#1.",
			sent: []string{"request-changes #1   Good."}, reads: 1},
		{name: "request changes with no right", id: "pr.requestChanges", args: prText, agent: "claude", status: callNo, summary: may("review pull requests")},
		{name: "request changes with no text", id: "pr.requestChanges", args: pr1, status: callNo, summary: "Give the repo, the PR number and the text."},
		{name: "comment", id: "pr.comment", args: prText, agent: "claude", status: callOK, summary: "Comment added to fake/app#1.",
			sent: []string{"comment #1   Good."}, reads: 1},
		{name: "comment with no right", id: "pr.comment", args: prText, agent: "claude", set: pullSettings{rights: noRights}, status: callNo,
			summary: may("comment on pull requests")},

		{name: "merge", id: "pr.merge", args: pr1, status: callOK, summary: "fake/app#1 is merged (squash).", sent: []string{"merge #1 squash abc1234"},
			rows: []string{"gh-pr:fake/app#1:merged FAKE-1 human: #1 merged"}, reads: 1},
		{name: "merge of a pull request that is not loaded", id: "pr.merge", args: `{"repo":"fake/app","number":1,"method":"rebase"}`,
			before: unloaded, status: callOK, summary: "fake/app#1 is merged (rebase).", sent: []string{"merge #1 rebase"}, reads: 1},
		{name: "merge with a bad method", id: "pr.merge", args: `{"repo":"fake/app","number":1,"method":"fast"}`, status: callNo,
			summary: "The method is squash, merge or rebase."},
		{name: "merge with no right", id: "pr.merge", args: pr1, agent: "claude", status: callNo, summary: may("merge pull requests")},
		{name: "merge with the right", id: "pr.merge", args: pr1, agent: "claude", set: pullSettings{rights: allRights}, status: callOK,
			summary: "fake/app#1 is merged (squash).", sent: []string{"merge #1 squash abc1234"},
			rows: []string{"gh-pr:fake/app#1:merged FAKE-1 agent: #1 merged"}, reads: 1},
		{name: "merge that the project of the item forbids", id: "pr.merge", args: pr1, agent: "claude",
			set: pullSettings{rights: allRights, fake: off}, status: callNo, summary: noShip},
		{name: "merge that one of two projects forbids, by a link to the owner", id: "pr.merge", args: pr1, agent: "claude",
			set: pullSettings{rights: allRights, ops: off}, status: callNo, summary: noShip},
		{name: "merge of a pull request with no item that a project forbids", id: "pr.merge", args: pr1, agent: "claude",
			set: pullSettings{rights: allRights, ops: off}, before: unloaded, status: callNo, summary: noShip},
		{name: "a person merges when the project forbids an agent", id: "pr.merge", args: pr1, set: pullSettings{fake: off}, status: callOK,
			summary: "fake/app#1 is merged (squash).", sent: []string{"merge #1 squash abc1234"},
			rows: []string{"gh-pr:fake/app#1:merged FAKE-1 human: #1 merged"}, reads: 1},
		{name: "merge of a head that moved", id: "pr.merge", args: pr1, status: callFailed, summary: "Head branch was modified.",
			before: func(p *pulls) { p.host.perform = vendors.Vendor("409", "Head branch was modified.") }, sent: []string{"merge #1 squash abc1234"}},

		{name: "close", id: "pr.close", args: pr1, status: callOK, summary: "fake/app#1 is closed.", sent: []string{"close #1"},
			rows: []string{"gh-pr:fake/app#1:closed FAKE-1 human: #1 closed"}, reads: 1},
		{name: "close with no right", id: "pr.close", args: pr1, agent: "claude", status: callNo, summary: may("close pull requests")},

		{name: "delete the branch of an open pull request", id: "pr.deleteBranch", args: pr1, status: callNo,
			summary: "fake/app#1 is open. Merge or close it first."},
		{name: "delete a branch", id: "pr.deleteBranch", args: pr1, agent: "claude", before: closed, status: callOK,
			summary: "Branch FAKE-1 is deleted.", reads: 1},
		{name: "delete a branch with no right", id: "pr.deleteBranch", args: pr1, agent: "claude", set: pullSettings{rights: noRights}, status: callNo,
			summary: may("delete branches of pull requests")},
		{name: "delete the branch of a pull request that is not loaded", id: "pr.deleteBranch", args: `{"repo":"fake/app","number":4}`,
			status: callNo, summary: "OverSire has no loaded PR fake/app#4."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newPulls(t, tt.set)
			if tt.before != nil {
				tt.before(p)
			}
			res, err := p.run(t.Context(), tt.id, tt.args, tt.agent)
			if err != nil || res.Status != tt.status || res.Summary != tt.summary || !strings.Contains(string(res.Data), tt.data) {
				t.Fatalf("got %v %q %s: %v", res.Status, res.Summary, res.Data, err)
			}
			if rows := p.written(); !slices.Equal(p.host.sent, tt.sent) || !slices.Equal(rows, append([]string{}, tt.rows...)) || len(p.log) != tt.reads {
				t.Fatalf("sent %q, rows %q, log %q", p.host.sent, rows, p.log)
			}
			if tt.name == "delete a branch" && !slices.Equal(p.host.deleted, []string{"FAKE-1"}) {
				t.Fatal(p.host.deleted)
			}
		})
	}
}

// A comment goes on when its caller leaves, and a repeat does not add it again.
func TestCommentOfACallerThatLeaves(t *testing.T) {
	p := newPulls(t, pullSettings{})
	p.host.entered, p.host.release = make(chan struct{}, 2), make(chan struct{})
	ctx, leave := context.WithCancel(t.Context())
	go func() {
		<-p.host.entered
		leave()
	}()
	if res, err := p.run(ctx, "pr.comment", prText, ""); err == nil {
		t.Fatal("got an answer", res)
	}
	close(p.host.release)
	res, err := p.run(t.Context(), "pr.comment", prText, "")
	if err != nil || res.Status != callOK || len(p.host.sent) != 1 {
		t.Fatal(res, err, p.host.sent)
	}
}

func TestOpenPR(t *testing.T) {
	const head = "def5678def5678def5678def5678def5678def567"
	ask := func(sha string) string {
		return `{"key":"fake-2","remote":"git@github.com:fake/app.git","folder":"app","branch":"FAKE-2","title":"T","body":"","headSha":"` + sha + `"}`
	}
	// opened gives the branch a pull request, then changes it.
	opened := func(change code.ChangeActionType) func(*pulls) {
		return func(p *pulls) {
			c, err := p.host.OpenChange(p.t.Context(), p.host.RepoRef("fake/app"), code.ChangeDraft{Head: "FAKE-2", Title: "Old"})
			if err == nil && change != "" {
				err = p.host.FakeCodeHost.Perform(p.t.Context(), code.ChangeRef{Number: c.Number}, code.ChangeAction{Type: change})
			}
			if err != nil {
				p.t.Fatal(err)
			}
		}
	}
	for _, tt := range []struct {
		name, args string
		before     func(*pulls)
		status     coreapp.AppCallStatus
		summary    string
		data       string
		rows       []string
		linked     bool
	}{
		{name: "new", args: ask(head), status: callOK, summary: "PR #2 is open: https://code.fake/fake/app/pull/2",
			data:   `{"repo":"fake/app","folder":"app","number":2,"url":"https://code.fake/fake/app/pull/2","branch":"FAKE-2","base":"main","headSha":"` + head + `","state":"open"}`,
			rows:   []string{"gh-pr:fake/app#2:opened FAKE-2 human: #2 T", "item.link_added FAKE-2 human: PR #2", "item.state_changed FAKE-2 human: Todo → In Progress"},
			linked: true},
		{name: "open with a new head", args: ask(head), before: opened(""), status: callOK, summary: "PR #2 is open: https://code.fake/fake/app/pull/2",
			rows: []string{"gh-pr:fake/app#2:updated:" + head + " FAKE-2 human: #2 new head def5678", "item.state_changed FAKE-2 human: Todo → In Progress"}},
		{name: "merged at the same head", args: ask("abc1234def"), before: opened(code.ChangeMerge), status: callOK,
			summary: "PR #2 of fake/app is merged already.", data: `"headSha":"abc1234def","state":"merged"`},
		{name: "closed", args: ask(head), before: opened(code.ChangeClose), status: callOK, summary: "PR #3 is open: https://code.fake/fake/app/pull/3",
			rows:   []string{"gh-pr:fake/app#3:opened FAKE-2 human: #3 T", "item.link_added FAKE-2 human: PR #3", "item.state_changed FAKE-2 human: Todo → In Progress"},
			linked: true},
		{name: "no link to the repo", args: `{"key":"FAKE-2","remote":"https://github.com/other/x","branch":"b","title":"T","body":"B","headSha":"a"}`,
			status: callNo, summary: "Add other/x in Project settings › Links › GitHub, or run: oversire project links FAKE --add other/x"},
		{name: "not on GitHub", args: `{"key":"FAKE-2","remote":"/tmp/x.git","branch":"b","title":"T","body":"B","headSha":"a"}`,
			status: callNo, summary: "The remote /tmp/x.git is not on GitHub."},
		{name: "no body", args: `{"key":"FAKE-2","remote":"r","branch":"b","title":"T","headSha":"a"}`, status: callNo,
			summary: "Give the key, the remote, the branch, the title, the body and the head commit."},
		{name: "branch not pushed", args: ask(head), before: func(p *pulls) { p.host.open = vendors.Vendor("422", "Validation Failed: head is invalid") },
			status: callFailed, summary: "Push FAKE-2 first."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newPulls(t, pullSettings{})
			if tt.before != nil {
				tt.before(p)
			}
			res, err := p.run(t.Context(), "review.openPR", tt.args, "")
			if err != nil || res.Status != tt.status || res.Summary != tt.summary || !strings.Contains(string(res.Data), tt.data) {
				t.Fatalf("got %v %q %s: %v", res.Status, res.Summary, res.Data, err)
			}
			links, _ := p.tracker.Links(t.Context(), vendors.ItemRef{ID: "i2"})
			if rows := p.written(); !slices.Equal(rows, append([]string{}, tt.rows...)) || (len(links) == 1) != tt.linked {
				t.Fatalf("rows %q, links %q", rows, links)
			}
		})
	}
}

func TestMergePR(t *testing.T) {
	const args = `{"key":"fake-1","repo":"fake/app","number":1,"headSha":"abc"}`
	merged := []string{"gh-pr:fake/app#1:merged FAKE-1 human: #1 merged"}
	landed := []string{`landed FAKE-1 fake/app/app#1 merged abc1234 1 rows, caller ""`, "read fake/app"}
	sent := []string{"merge #1 squash abc1234"}
	refused := func(code string) func(*pulls) {
		return func(p *pulls) { p.host.perform = vendors.Vendor(code, "Not mergeable.") }
	}
	for _, tt := range []struct {
		name, args, agent string
		set               pullSettings
		before            func(*pulls)
		status            coreapp.AppCallStatus
		summary           string
		sent, rows, log   []string
	}{
		{name: "a person", args: args, status: callOK, summary: "PR #1 of fake/app is merged (squash).", sent: sent, rows: merged, log: landed},
		{name: "an agent with its caller, by the method of the project", agent: "claude", set: pullSettings{fake: `{"merge":"rebase"}`},
			args:   `{"key":"FAKE-1","repo":"fake/app","number":1,"headSha":"abc1234","caller":{"session":"s1"}}`,
			status: callOK, summary: "PR #1 of fake/app is merged (rebase).", sent: []string{"merge #1 rebase abc1234"},
			rows: []string{"gh-pr:fake/app#1:merged FAKE-1 agent: #1 merged"},
			log:  []string{`landed FAKE-1 fake/app/app#1 merged abc1234 1 rows, caller "s1"`, "read fake/app"}},
		{name: "an agent that the project forbids", agent: "claude", args: args, set: pullSettings{fake: `{"shipMerges":false}`}, status: callNo,
			summary: "This project does not let an agent merge. A person merges PR #1 on GitHub."},
		{name: "a head that moved before the check", args: `{"key":"FAKE-1","repo":"fake/app","number":1,"headSha":"fff0000000"}`, status: callFailed,
			summary: "The PR head moved: GitHub has abc1234, the review has fff0000. Run oversire review ready again."},
		{name: "a head that moved after the check", args: args, before: refused("409"), status: callFailed, summary: "Refused: Not mergeable.", sent: sent},
		{name: "not mergeable", args: args, before: refused("405"), status: callFailed, summary: "Refused: Not mergeable.", sent: sent},
		{name: "merged already", args: args, status: callFailed, summary: "PR #1 of fake/app is merged already.", before: func(p *pulls) {
			if err := p.host.FakeCodeHost.Perform(p.t.Context(), code.ChangeRef{Number: 1}, code.ChangeAction{Type: code.ChangeMerge}); err != nil {
				p.t.Fatal(err)
			}
		}},
		{name: "a pull request that the review does not list", args: args, before: func(p *pulls) { p.listed = nil }, status: callFailed,
			summary: "OverSire does not know PR #1. Run oversire review ready first."},
		{name: "no head", args: `{"key":"FAKE-1","repo":"fake/app","number":1}`, status: callNo,
			summary: "Give the key, the repo, the PR number and the head commit."},
		{name: "no item", args: `{"key":"FAKE-9","repo":"fake/app","number":1,"headSha":"abc"}`, status: callNo,
			summary: "OverSire has no loaded item FAKE-9."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newPulls(t, tt.set)
			p.listed = []codereview.ReviewPR{{Repo: "fake/app", Folder: "app", Number: 1, Branch: "FAKE-1"}}
			if tt.before != nil {
				tt.before(p)
			}
			res, err := p.run(t.Context(), "review.mergePR", tt.args, tt.agent)
			if err != nil || res.Status != tt.status || res.Summary != tt.summary {
				t.Fatalf("got %v %q: %v", res.Status, res.Summary, err)
			}
			if rows := p.written(); !slices.Equal(p.host.sent, tt.sent) || !slices.Equal(rows, append([]string{}, tt.rows...)) || !slices.Equal(p.log, tt.log) {
				t.Fatalf("sent %q, rows %q, log %q", p.host.sent, rows, p.log)
			}
			if tt.status == callOK && string(res.Data) != `{"key":"FAKE-1","merged":true,"done":true,"removed":false}` {
				t.Fatalf("data %s", res.Data)
			}
		})
	}
}
