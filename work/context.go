package work

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/code/binding"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/session"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/poll"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// The limits of the facts.
const (
	factsBody     = 4_000
	factsText     = 300
	factsActivity = 10
	factsJobRuns  = 3 // the failed runs whose jobs a call reads
)

// QueueFact is in internal/flow/queue.
type QueueFact = queue.QueueFact

type progressFact struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

type relationFact struct {
	Kind  wire.RelationKind `json:"kind"`
	Key   string            `json:"key"`
	Title string            `json:"title,omitempty"`
	Done  *bool             `json:"done,omitempty"`
}

type prFact struct {
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	State     string `json:"state"`
	URL       string `json:"url"`
	Head      string `json:"head"`
	Base      string `json:"base"`
	Draft     bool   `json:"draft"`
	Review    string `json:"review,omitempty"`
	Author    string `json:"author"`
	Mine      bool   `json:"mine"`
	UpdatedAt string `json:"updatedAt"`
}

type jobFact struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion,omitempty"`
	URL        string `json:"url,omitempty"`
}

type runFact struct {
	Repo       string     `json:"repo"`
	ID         string     `json:"id"`
	Workflow   string     `json:"workflow"`
	Branch     string     `json:"branch"`
	Sha        string     `json:"sha"`
	Status     string     `json:"status"`
	Conclusion string     `json:"conclusion,omitempty"`
	URL        string     `json:"url"`
	UpdatedAt  string     `json:"updatedAt"`
	PR         int        `json:"pr,omitempty"` // the pull request whose head the run tests
	OnBase     bool       `json:"onBase"`
	FailedJobs *[]jobFact `json:"failedJobs,omitempty"` // nil: not read
}

func (r runFact) failed() bool { return r.Status == "completed" && r.Conclusion == "failure" }

type orderFact struct {
	ID        string     `json:"id"`
	State     wire.State `json:"state"`
	Runner    string     `json:"runner"`
	CreatedAt string     `json:"createdAt"`
	Hold      string     `json:"hold,omitempty"`
}

type activityFact struct {
	At    string `json:"at"`
	Text  string `json:"text"`
	Actor string `json:"actor,omitempty"`
}

// itemFact is the item with its description.
type itemFact struct {
	wire.ItemRow
	Body string `json:"body,omitempty"`
}

// Facts is all that the daemon knows about one work item. The JSON names are those of WorkFacts in the app.
type Facts struct {
	Key        string                 `json:"key"`
	Item       *itemFact              `json:"item,omitempty"`
	SubItems   []wire.SubItemRow      `json:"subItems"`
	Progress   *progressFact          `json:"progress,omitempty"`
	Relations  []relationFact         `json:"relations,omitzero"` // nil: the tracker has none, or they are not read
	Blockers   []string               `json:"blockers"`
	Areas      []string               `json:"areas"`
	Branch     string                 `json:"branch,omitempty"`
	BranchFrom string                 `json:"branchFrom,omitempty"` // checkout, pr or template
	PRs        []prFact               `json:"prs"`
	Runs       []runFact              `json:"runs"`
	CI         string                 `json:"ci,omitempty"` // ok, running or failed
	Sessions   []twork.SessionFact    `json:"sessions"`
	Questions  []session.QuestionFact `json:"questions"`
	Queue      *QueueFact             `json:"queue,omitempty"`
	Orders     []orderFact            `json:"orders"`
	Activity   []activityFact         `json:"activity"` // the newest first
	Notes      []string               `json:"notes"`    // the facts that are not known, and why
}

// summary is one line, as the app wrote it.
func (f Facts) summary() string {
	if f.Item == nil {
		return "No loaded item " + f.Key + "."
	}
	parts := []string{f.Item.Key + " " + cmp.Or(f.Item.Status, f.Item.Group)}
	count := func(n int, word string) {
		if n == 1 {
			parts = append(parts, "1 "+word)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d %ss", n, word))
		}
	}
	count(len(f.PRs), "PR")
	if f.CI != "" {
		parts = append(parts, "CI "+f.CI)
	}
	count(len(f.Sessions), "session")
	count(len(f.Questions), "question")
	if q := f.Queue; q != nil {
		parts = append(parts, fmt.Sprintf("queue %d of %d", q.Position, q.Length))
	}
	if len(f.Blockers) > 0 {
		parts = append(parts, "blocked by "+strings.Join(f.Blockers, ", "))
	}
	return strings.Join(parts, " · ")
}

// Repos gives the adapters of the repos that the daemon reads.
type Repos interface {
	CI(repo string) (provider.CIProvider, bool)
	Host(repo string) (provider.CodeHost, bool)
}

// untracked refuses a repo that the daemon does not read.
func untracked(repo string) error { return action.NotAllowed("%s is not a repo of OverSire.", repo) }

// ContextOptions are the parts of a Context. Queue, Sessions and Questions come from the daemon: their packages
// import work.
type ContextOptions struct {
	Board     *twork.Board
	Docs      *docs.Book
	Relations *twork.Relations
	Repos     Repos          // the CI of a repo, for the failed jobs
	Bindings  *binding.Index // the branch of a checkout
	Queue     func(key string) (QueueFact, bool)
	Sessions  func(key string) []twork.SessionFact
	Questions func(key string) []session.QuestionFact
	Orders    fleet.Collection[wire.WorkOrder] // `work-orders`; the cloud writes it
}

// Context answers work.context.
type Context struct{ o ContextOptions }

func NewContext(o ContextOptions) *Context { return &Context{o: o} }

// Actions gives the entries of the table.
func (x *Context) Actions() []action.Spec {
	return []action.Spec{{ID: "work.context", Title: "Work context", Kind: action.Read, Command: "item context", Run: x.read,
		Help: "Reads all that OverSire knows about an item: item, sub-items, relations, blockers, areas, branch, PRs, runs with " +
			"failed jobs, agent sessions on all machines, open questions, queue position and why it waits, work orders, last " +
			"activity. `notes` tells what is not known.",
		Args: []action.Arg{{Name: "key", Type: action.String, Help: "The item key, for example OVERSIRE-12.", Required: true}}}}
}

func (x *Context) read(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Key string }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	key := strings.ToUpper(strings.TrimSpace(in.Key))
	if key == "" {
		return action.Answer{}, action.NotAllowed("Give the key of an item, for example OVERSIRE-12.")
	}
	f := x.known(key)
	b := x.o.Board
	it, err := b.Ask(ctx, key)
	found := err == nil
	switch {
	case action.Refused(err):
		f.Notes = append(f.Notes, "OverSire has no loaded item "+key+".")
	case err != nil: // the code and the sessions are still known
		f.Notes = append(f.Notes, "The item did not load: "+err.Error())
	}
	linked, err := x.code(&f)
	if err != nil {
		return action.Answer{}, err
	}
	if !found && len(f.PRs) == 0 && len(f.Sessions) == 0 {
		return action.Answer{}, action.NotAllowed("OverSire has no loaded item %s.", key)
	}
	var s twork.Snap
	if found {
		s = twork.WithCategories(it.Project, b.Options().Settings.Now())
		x.item(ctx, &f, s, it)
	}
	x.branch(&f, s, it, found)
	x.runs(ctx, &f, linked)
	if q, ok := x.o.Queue(key); ok {
		f.Queue = &q
	}
	if err := x.orders(&f); err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: f.summary(), Data: action.Clip(f, action.ReadLimit)}, nil
}

// known starts the facts with the sessions and the questions of the daemon.
func (x *Context) known(key string) Facts {
	f := Facts{Key: key, SubItems: []wire.SubItemRow{}, Blockers: []string{}, Areas: []string{}, PRs: []prFact{}, Runs: []runFact{},
		Sessions: append([]twork.SessionFact{}, x.o.Sessions(key)...), Questions: append([]session.QuestionFact{}, x.o.Questions(key)...),
		Orders: []orderFact{}, Activity: []activityFact{}, Notes: []string{}}
	for n := range f.Sessions {
		f.Sessions[n].Message = shorten(f.Sessions[n].Message, factsText)
	}
	for n := range f.Questions {
		f.Questions[n].Text = shorten(f.Questions[n].Text, factsText)
	}
	return f
}

// orders adds the work orders of the item, newest first.
func (x *Context) orders(f *Facts) error {
	orders, err := x.o.Orders.All()
	if err != nil {
		return err
	}
	for _, o := range orders {
		req, ok := o.Payload.(wire.LaunchRequest)
		if !ok {
			continue
		}
		of := filepath.Base(req.Repo)
		if req.Item != nil && req.Item.Key != "" {
			of = req.Item.Key
		}
		if !strings.EqualFold(of, f.Key) {
			continue
		}
		f.Orders = append(f.Orders, orderFact{ID: o.ID, State: o.State, Runner: o.Runner, CreatedAt: twork.Stamp(o.CreatedAt),
			Hold: holdText(o.Hold)})
	}
	slices.SortFunc(f.Orders, func(a, b orderFact) int {
		return cmp.Or(cmp.Compare(b.CreatedAt, a.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	return nil
}

func holdText(h *wire.WorkOrderHold) string {
	switch {
	case h == nil:
		return ""
	case len(h.Blockers) > 0:
		keys := make([]string, len(h.Blockers))
		for n, b := range h.Blockers {
			keys[n] = b.Key
		}
		return "Held: waits on " + strings.Join(keys, ", ")
	case len(h.Areas) == 1:
		return "Held: area " + h.Areas[0] + " busy"
	case len(h.Areas) > 1:
		return "Held: areas " + strings.Join(h.Areas, ", ") + " busy"
	}
	return "Held"
}

// code adds the pull requests of the item, and gives its runs by repo, newest first.
func (x *Context) code(f *Facts) (map[string][]wire.CIRun, error) {
	b := x.o.Board
	projects, err := b.Projects()
	if err != nil {
		return nil, err
	}
	links := poll.Links{Rules: b.Options().Settings.Now().Linking}
	for _, p := range projects {
		links.Projects = append(links.Projects, p.Summary.Identifier)
	}
	if w, ok := x.o.Bindings.Get(f.Key); ok {
		links.Worktrees = []poll.Worktree{{Branch: w.Branch, Item: f.Key}}
	}
	user := x.o.Docs.CodeUser()
	linked := map[string][]wire.CIRun{}
	for _, repo := range x.o.Docs.TrackedRepos(b.Options().Settings.Now()) {
		list, _ := x.o.Docs.Changes(repo)
		links.Changes = map[string][]provider.ChangeRequest{repo: list}
		for _, p := range list {
			if links.OfChange(repo, p) == f.Key {
				f.PRs = append(f.PRs, prFact{Repo: repo, Number: p.Number, Title: p.Title, State: p.State, URL: p.URL,
					Head: p.HeadRefName, Base: p.BaseRefName, Draft: p.IsDraft, Review: p.ReviewDecision, Author: p.Author.Login,
					Mine: user != "" && strings.EqualFold(p.Author.Login, user), UpdatedAt: p.UpdatedAt})
			}
		}
		runs, _ := x.o.Docs.Runs(repo)
		for _, run := range runs {
			if links.OfRun(repo, run.Linked()) == f.Key {
				linked[repo] = append(linked[repo], run)
			}
		}
	}
	slices.SortStableFunc(f.PRs, func(a, b prFact) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
	for _, list := range linked {
		newestFirst(list)
	}
	return linked, nil
}

func newestFirst(runs []wire.CIRun) {
	slices.SortStableFunc(runs, func(a, b wire.CIRun) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
}

func (x *Context) item(ctx context.Context, f *Facts, s twork.Snap, it twork.Item) {
	b := x.o.Board
	row := s.Row(it.Item)
	row.StatusID = "" // WorkFacts has no status id
	f.Item = &itemFact{row, shorten(it.Item.Body, factsBody)}
	below := s.OpenBelow()
	kids := s.Children(it.Item.ID)
	f.SubItems = s.SubRows(kids)
	for n := range f.SubItems {
		f.SubItems[n].StatusID = ""
	}
	var p progressFact
	if p.Done, p.Total = s.SubProgress(it.Item.ID, below); p.Total > 0 {
		f.Progress = &p
	}
	if n := p.Total - len(kids); n > 0 {
		f.Notes = append(f.Notes, fmt.Sprintf("%d sub-items are not loaded.", n))
	}
	x.relations(ctx, f, it)
	areas, err := fleet.NewCollection[struct {
		Item  wire.ItemRef `json:"item"`
		Areas []string     `json:"areas"`
	}](b.Options().Store, "item-areas", b.Options().Machine).All()
	if err != nil {
		f.Notes = append(f.Notes, "The code areas did not load: "+err.Error())
	}
	for _, a := range areas {
		if strings.EqualFold(a.Item.Key, f.Key) {
			f.Areas = append(f.Areas, a.Areas...)
		}
	}
	x.activity(ctx, f, s, it)
}

func (x *Context) relations(ctx context.Context, f *Facts, it twork.Item) {
	b := x.o.Board
	t, err := b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		f.Notes = append(f.Notes, "The relations did not load: "+err.Error())
		return
	}
	if _, ok := t.(provider.RelationManager); !ok {
		return
	}
	if err := x.o.Relations.Load(ctx, []string{f.Key}); err != nil {
		f.Notes = append(f.Notes, "The relations did not load: "+err.Error())
		return
	}
	list, loaded := x.o.Relations.Of(f.Key)
	if !loaded {
		note := "The relations are not loaded yet."
		if err := x.o.Relations.Failure(f.Key); err != nil {
			note = "The relations did not load: " + err.Error()
		}
		f.Notes = append(f.Notes, note)
		return
	}
	f.Relations = []relationFact{}
	titles, err := b.Titles(list)
	if err != nil {
		f.Notes = append(f.Notes, "The titles of the relations did not load: "+err.Error())
	}
	outside := b.Outside()
	for _, r := range list {
		row := relationFact{Kind: r.Kind, Key: r.Item.Key, Title: titles[strings.ToUpper(r.Item.Key)]}
		if done, known := outside(r.Item.Key); known {
			row.Done = &done
		}
		f.Relations = append(f.Relations, row)
	}
	open, _ := b.Blockers(x.o.Relations, f.Key)
	f.Blockers = append(f.Blockers, open...)
}

// activity gives the timeline of the tracker. With none, it gives the changes that the reads saw.
func (x *Context) activity(ctx context.Context, f *Facts, s twork.Snap, it twork.Item) {
	b := x.o.Board
	var list []provider.ActivityEntry
	if t, err := b.Tracker(ctx, s.Summary.Ref.Account); err == nil {
		if timeline, ok := t.(provider.TimelineReader); ok {
			present, _ := s.Option(it.Item.StatusOptionID)
			list, _ = timeline.Timeline(provider.WithUser(ctx), it.Ref(), s.StatusOptions, present.Name)
		}
	}
	if len(list) == 0 {
		all, err := x.o.Docs.Activity("", time.Time{})
		if err != nil {
			f.Notes = append(f.Notes, "The activity did not load: "+err.Error())
		}
		list = slices.DeleteFunc(all, func(e provider.ActivityEntry) bool { return e.ItemID != it.Item.ID })
	}
	slices.SortStableFunc(list, func(a, b provider.ActivityEntry) int { return b.At.Compare(a.At) })
	for _, e := range list[:min(len(list), factsActivity)] {
		row := activityFact{At: twork.Stamp(e.At), Text: e.Text, Actor: e.Actor}
		if c := e.Change.Last; e.Change.Kind == "comments" && c != nil {
			row = activityFact{At: twork.Stamp(c.CreatedAt), Text: "Comment: " + shorten(c.Body, factsText), Actor: c.Author}
		}
		f.Activity = append(f.Activity, row)
	}
}

// branch comes from a checkout, then a pull request, then the template of the project.
func (x *Context) branch(f *Facts, s twork.Snap, it twork.Item, found bool) {
	if w, ok := x.o.Bindings.Get(f.Key); ok && w.Branch != "" {
		f.Branch, f.BranchFrom = w.Branch, "checkout"
	} else if len(f.PRs) > 0 {
		f.Branch, f.BranchFrom = f.PRs[0].Head, "pr"
	} else if found {
		template := x.o.Board.Options().Settings.Now().Project(s.Summary.Identifier).BranchTemplate
		f.Branch, f.BranchFrom = binding.BranchName(template, it.Item.Key, it.Item.Title), "template"
	}
}

// runPick adds runs to the facts: the latest run of each workflow and branch of a list, and each run one time.
type runPick struct {
	docs *docs.Book
	f    *Facts
	seen map[string]bool
	all  map[string][]wire.CIRun // the runs of each repo that of read, newest first
}

func (p *runPick) add(repo string, list []wire.CIRun, onBase bool) {
	latest := map[string]bool{}
	for _, r := range list {
		workflow := cmp.Or(r.WorkflowName, r.Name)
		if latest[workflow+"|"+r.HeadBranch] {
			continue
		}
		latest[workflow+"|"+r.HeadBranch] = true
		if p.seen[repo+"|"+r.ID] {
			continue
		}
		p.seen[repo+"|"+r.ID] = true
		row := runFact{Repo: repo, ID: r.ID, Workflow: workflow, Branch: r.HeadBranch, Sha: r.HeadSha, Status: r.Status,
			Conclusion: r.Conclusion, URL: r.URL, UpdatedAt: r.UpdatedAt, OnBase: onBase}
		n := slices.IndexFunc(p.f.PRs, func(c prFact) bool { return c.Repo == repo && c.Head == r.HeadBranch })
		if n >= 0 && !onBase {
			row.PR = p.f.PRs[n].Number
		}
		p.f.Runs = append(p.f.Runs, row)
	}
}

// of gives the runs of repo on the branches that match, newest first.
func (p *runPick) of(repo string, match func(branch string) bool) []wire.CIRun {
	if p.all[repo] == nil {
		p.all[repo], _ = p.docs.Runs(repo)
		newestFirst(p.all[repo])
	}
	var out []wire.CIRun
	for _, r := range p.all[repo] {
		if match(r.HeadBranch) {
			out = append(out, r)
		}
	}
	return out
}

// bases gives the base branches of the pull requests of repo, or the usual base branches.
func (f Facts) bases(repo string) []string {
	var bases []string
	for _, p := range f.PRs {
		if p.Repo == repo {
			bases = append(bases, p.Base)
		}
	}
	if len(bases) == 0 {
		return []string{"main", "develop"}
	}
	return bases
}

// runs adds the latest run of each workflow: on each head of a pull request, on the other linked branches, and on the
// base branches of the repos. It reads the jobs of the first failed runs.
func (x *Context) runs(ctx context.Context, f *Facts, linked map[string][]wire.CIRun) {
	pick := runPick{docs: x.o.Docs, f: f, seen: map[string]bool{}, all: map[string][]wire.CIRun{}}
	repos := slices.Collect(maps.Keys(linked))
	for _, p := range f.PRs {
		pick.add(p.Repo, pick.of(p.Repo, func(b string) bool { return b == p.Head }), false)
		repos = append(repos, p.Repo)
	}
	for _, repo := range slices.Sorted(maps.Keys(linked)) {
		pick.add(repo, linked[repo], false)
	}
	slices.Sort(repos)
	for _, repo := range slices.Compact(repos) {
		bases := f.bases(repo)
		pick.add(repo, pick.of(repo, func(b string) bool { return slices.Contains(bases, b) }), true)
	}
	f.CI = ciWord(linked)
	x.failedJobs(ctx, f)
}

// failedJobs reads the jobs of the first failed runs.
func (x *Context) failedJobs(ctx context.Context, f *Facts) {
	read := 0
	for n := range f.Runs {
		r := &f.Runs[n]
		if !r.failed() || read == factsJobRuns {
			continue
		}
		read++
		jobs, err := x.jobs(ctx, r.Repo, r.ID)
		if err != nil {
			f.Notes = append(f.Notes, "The jobs of run "+r.ID+" did not load.")
			continue
		}
		r.FailedJobs = &jobs
	}
}

// ciWord is the state of the latest run of each workflow on the item branches, or "" with no run.
func ciWord(linked map[string][]wire.CIRun) string {
	word := ""
	for _, list := range linked {
		seen := map[string]bool{}
		for _, r := range list {
			if workflow := cmp.Or(r.WorkflowName, r.Name); !seen[workflow] {
				seen[workflow] = true
				switch {
				case r.Status != "completed":
					return "running"
				case r.Conclusion == "failure":
					word = "failed"
				default:
					word = cmp.Or(word, "ok")
				}
			}
		}
	}
	return word
}

// jobs gives the failed jobs of a run.
func (x *Context) jobs(ctx context.Context, repo, runID string) ([]jobFact, error) {
	c, ok := x.o.Repos.CI(repo)
	if !ok {
		return nil, untracked(repo)
	}
	ref := c.RepoRef(repo)
	list, err := c.Jobs(provider.WithUser(ctx), wire.RunRef{Account: ref.Account, Repo: &ref, ID: runID})
	out := []jobFact{}
	for _, j := range list {
		if j.Conclusion == "failure" {
			out = append(out, jobFact{ID: j.ID, Name: j.Name, Conclusion: j.Conclusion, URL: j.URL})
		}
	}
	return out, err
}

// shorten gives the trimmed start of s, with a mark when it cuts.
func shorten(s string, limit int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return string(r)
}
