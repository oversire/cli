package review

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// The actions on the pull requests: the reads and writes of the user, and the two of a review in pull request mode
// (OVERSIRE-615, 1269).

// ChangeOptions are the parts of Changes.
type ChangeOptions struct {
	Board    *work.Board
	Docs     pullDocs
	Settings *settings.Book
	Acts     actionRunner // run.list, item.link and item.setStatus
	ItemOf   func(repo string, c code.ChangeRequest) string
	// Listed gives the pull requests of the code review of key.
	Listed func(ctx context.Context, key string) []ReviewPR
	// Landed is the step after a merge of a review. Nil does nothing.
	Landed func(ctx context.Context, key string, pr ReviewPR, caller *session.MergeCaller) (LandResult, error)
	Log    *slog.Logger // nil is the default
}

// Changes runs the pull request actions.
type Changes struct{ o ChangeOptions }

func NewChanges(o ChangeOptions) *Changes {
	o.Log = cmp.Or(o.Log, slog.Default())
	return &Changes{o: o}
}

// actionRunner runs an action of the table (server.ActionBook).
type actionRunner interface {
	Run(ctx context.Context, id string, c app.Call) (app.Answer, error)
}

// pullDocs gives the loaded pull requests (poll.Book).
type pullDocs interface {
	CodeUser() string
	TrackedRepos(s settings.Settings) []string        // by name, with no case
	Changes(repo string) ([]code.ChangeRequest, bool) // the open ones
	EndedChanges(repo string) []code.ChangeRequest    // merged or closed lately
}

// repoChanges are the loaded pull requests of one tracked repo.
type repoChanges struct {
	Repo string
	List []code.ChangeRequest
}

// loadedChanges gives the loaded pull requests of the tracked repo repo, with no case, or of each tracked repo when
// repo is empty. user is the login of the user on the code host.
func loadedChanges(b *work.Board, d pullDocs, repo string) (user string, out []repoChanges) {
	for _, r := range d.TrackedRepos(b.Options().Settings.Now()) {
		if repo == "" || strings.EqualFold(r, repo) {
			list, _ := d.Changes(r)
			out = append(out, repoChanges{Repo: r, List: list})
		}
	}
	return d.CodeUser(), out
}

// known gives the pull requests of loadedChanges, and after them those that merged or closed lately.
func (c *Changes) known(repo string) (user string, out []repoChanges) {
	user, out = loadedChanges(c.o.Board, c.o.Docs, repo)
	for n := range out {
		out[n].List = append(out[n].List, c.o.Docs.EndedChanges(out[n].Repo)...)
	}
	return user, out
}

// openAsk is the input of review.openPR.
type openAsk struct {
	Key     string `json:"key"`
	Remote  string `json:"remote"`
	Folder  string `json:"folder"`
	Branch  string `json:"branch"`
	Base    string `json:"base"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	HeadSHA string `json:"headSha"`
}

// mergeAsk is the input of review.mergePR.
type mergeAsk struct {
	Key     string               `json:"key"`
	Repo    string               `json:"repo"`
	Number  int                  `json:"number"`
	Method  settings.MergeMethod `json:"method"`
	HeadSHA string               `json:"headSha"`
	Branch  string               `json:"branch"`
	Caller  *session.MergeCaller `json:"caller"`
}

// LandResult is the result of the merge of one pull request of a review.
type LandResult struct {
	Key     string `json:"key"`
	Merged  bool   `json:"merged"`
	Done    bool   `json:"done"`
	Removed bool   `json:"removed"`
	Kept    string `json:"kept,omitempty"`
}

const (
	// rowLimit is the byte limit of a read of pull requests. MCP cuts each answer itself.
	rowLimit  = 256_000
	badMethod = "The method is squash, merge or rebase."
	openNeeds = "Give the key, the remote, the branch, the title, the body and the head commit."
)

var methods = []settings.MergeMethod{settings.MethodSquash, settings.MethodMerge, settings.MethodRebase} //nolint:gochecknoglobals // a fixed list

func (c *Changes) Actions() []app.Action {
	arg := func(name string, t app.ActionArgType, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help}
	}
	must := func(name string, t app.ActionArgType, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: t, Help: help, Required: true}
	}
	repo := must("repo", app.ArgString, "The repo, for example oversire/oversire.")
	number := must("number", app.ArgInt, "The PR number.")
	spec := func(id, title, command string, kind app.ActionKind, run func(context.Context, app.Call) (app.Answer, error),
		help string, args ...app.ActionArg) app.Action {
		return app.Action{ID: id, Title: title, Command: command, Kind: kind, Run: run, Help: help, Args: args}
	}
	return []app.Action{
		spec("pr.list", "Pull requests", "pr ls", app.ActionRead, c.list,
			"Lists the loaded pull requests with their item key. `mine` true: yours; false: review requests. `state`: open, merged or closed. Returns {prs, total}.",
			arg("repo", app.ArgString, repo.Help), arg("mine", app.ArgBool, "True: your PRs. False: the PRs that ask for your review."),
			arg("state", app.ArgString, "open, merged or closed."), arg("limit", app.ArgInt, "Default 50, at most 200.")),
		spec("pr.get", "Pull request", "pr show", app.ActionRead, c.get,
			"Reads one loaded pull request: state, branches, review, size, labels, body, its item key and the latest run of each workflow on its head.",
			repo, number),
		spec("pr.approve", "Approve PR", "pr approve", app.ActionOutward, c.write(code.ChangeApprove),
			"Approves a pull request, with an optional review comment.", repo, number, arg("body", app.ArgString, "A review comment.")),
		spec("pr.merge", "Merge PR", "pr merge", app.ActionOutward, c.write(code.ChangeMerge),
			"Merges a pull request: squash (default), merge or rebase.", repo, number, arg("method", app.ArgString, "squash, merge or rebase.")),
		spec("pr.requestChanges", "Request changes", "pr request-changes", app.ActionOutward, c.write(code.ChangeRequestChanges),
			"Sends a review that asks for changes.", repo, number, must("body", app.ArgString, "What to change.")),
		spec("pr.comment", "Comment on PR", "pr comment", app.ActionOutward, c.write(code.ChangeComment),
			"Adds a Markdown comment to a pull request.", repo, number, must("body", app.ArgString, "The Markdown comment.")),
		spec("pr.close", "Close PR", "pr close", app.ActionOutward, c.write(code.ChangeClose),
			"Closes a pull request without a merge.", repo, number),
		spec("pr.deleteBranch", "Delete branch", "pr delete-branch", app.ActionOutward, c.deleteBranch,
			"Deletes the head branch of a merged or closed pull request on the code host.", repo, number),
		spec("review.openPR", "Open pull request", "review ready", app.ActionChange, c.openAction,
			"Opens a ready pull request for a pushed branch, or updates the open one. Links the pull request to the item and sets the item to In review. "+
				"When the branch has no open PR but a merged one at headSha, returns that PR with the state merged and changes nothing. "+
				"Returns {repo, folder, number, url, branch, base, headSha, state}.",
			must("key", app.ArgString, "The item key, for example OVERSIRE-12."), must("remote", app.ArgString, "The URL of the git remote."),
			arg("folder", app.ArgString, "The repo folder in the group."), must("branch", app.ArgString, "The pushed head branch."),
			arg("base", app.ArgString, "The base branch. Default: the base of the project setting, else the GitHub default."),
			must("title", app.ArgString, "The pull request title."), must("body", app.ArgString, "The pull request body in Markdown."),
			must("headSha", app.ArgString, "The commit at the tip of the branch.")),
		spec("review.mergePR", "Merge pull request", "review merge", app.ActionChange, c.mergeAction,
			"Merges the pull request of a review with the merge method of the project. The head commit must match `headSha`. "+
				"An agent merges only when the project lets ship merge. Returns {key, merged, done, removed, kept}.",
			must("key", app.ArgString, "The item key."), must("repo", app.ArgString, "The repo, owner/name."), must("number", app.ArgInt, "The PR number."),
			arg("method", app.ArgString, "squash, merge or rebase. Default: the method of the project."),
			must("headSha", app.ArgString, "The commit that the review checked."),
			arg("branch", app.ArgString, "The head branch. Default: the branch of the review."),
			arg("caller", app.ArgObject, "The session that merges: {session, paneKey, harnessSession}.")),
	}
}

// Reads.

// prRow is one pull request of pr.list and pr.get.
func (c *Changes) prRow(user, repo string, p code.ChangeRequest) PullRow {
	return PullRow{Repo: repo, Number: p.Number, Title: p.Title, State: p.State, URL: p.URL, Head: p.HeadRefName,
		Base: p.BaseRefName, Draft: p.IsDraft, Author: p.Author.Login, Mine: mine(user, p), UpdatedAt: p.UpdatedAt,
		HeadSHA: p.HeadSHA, Review: p.ReviewDecision, Item: c.o.ItemOf(repo, p), Additions: p.Additions, Deletions: p.Deletions}
}

func mine(user string, p code.ChangeRequest) bool {
	return user != "" && strings.EqualFold(p.Author.Login, user)
}

func (c *Changes) list(_ context.Context, call app.Call) (app.Answer, error) {
	var a struct {
		Repo  string `json:"repo"`
		Mine  *bool  `json:"mine"`
		State string `json:"state"`
		Limit *int   `json:"limit"`
	}
	if err := call.Decode(&a); err != nil {
		return app.Answer{}, err
	}
	type found struct {
		repo string
		pr   code.ChangeRequest
	}
	var all []found
	user, repos := c.known(a.Repo)
	for _, r := range repos {
		for _, p := range r.List {
			// A review request is open.
			asked := a.Mine != nil && !*a.Mine && a.State == "" && !strings.EqualFold(p.State, "open")
			if (a.Mine == nil || mine(user, p) == *a.Mine) && (a.State == "" || strings.EqualFold(p.State, a.State)) && !asked {
				all = append(all, found{r.Repo, p})
			}
		}
	}
	slices.SortStableFunc(all, func(x, y found) int { return strings.Compare(y.pr.UpdatedAt, x.pr.UpdatedAt) })
	limit := 50
	if a.Limit != nil {
		limit = min(200, max(1, *a.Limit))
	}
	rows := []PullRow{}
	for _, f := range all[:min(len(all), limit)] {
		rows = append(rows, c.prRow(user, f.repo, f.pr))
	}
	summary := fmt.Sprintf("%d PRs.", len(all))
	if len(all) == 1 {
		summary = "1 PR."
	}
	return app.Answer{Summary: summary, Data: app.ClipData(map[string]any{"prs": rows, "total": len(all)}, rowLimit)}, nil
}

// loaded gives a loaded pull request and the name of its tracked repo.
func (c *Changes) loaded(repo string, number int) (user, name string, p code.ChangeRequest, ok bool) {
	if repo == "" {
		return "", "", p, false
	}
	user, repos := c.known(repo)
	for _, r := range repos {
		if i := slices.IndexFunc(r.List, func(p code.ChangeRequest) bool { return p.Number == number }); i >= 0 {
			return user, r.Repo, r.List[i], true
		}
	}
	return user, repo, p, false
}

func noLoaded(repo string, number int) error {
	return app.NotAllowed("OverSire has no loaded PR %s#%d.", repo, number)
}

func (c *Changes) get(ctx context.Context, call app.Call) (app.Answer, error) {
	var a prArgs
	if err := call.Decode(&a); err != nil {
		return app.Answer{}, err
	}
	user, repo, p, ok := c.loaded(a.Repo, a.Number)
	if !ok {
		return app.Answer{}, noLoaded(a.Repo, a.Number)
	}
	row := struct {
		PullRow
		Runs []map[string]any `json:"runs"`
	}{c.prRow(user, repo, p), c.runs(ctx, repo, p.HeadRefName)}
	row.Body = p.Body
	for _, l := range p.Labels {
		row.Labels = append(row.Labels, l.Name)
	}
	return app.Answer{Summary: fmt.Sprintf("%s#%d %s (%s).", repo, p.Number, p.Title, strings.ToLower(p.State)),
		Data: app.ClipData(row, rowLimit)}, nil
}

// runs gives the latest run of each workflow on branch, as run.list gives them. A repo with no CI gives none.
func (c *Changes) runs(ctx context.Context, repo, branch string) []map[string]any {
	latest := []map[string]any{}
	var list struct {
		Runs []map[string]any `json:"runs"`
	}
	args, _ := json.Marshal(map[string]any{"repo": repo, "branch": branch, "limit": 200})
	a, err := c.o.Acts.Run(ctx, "run.list", app.Call{Args: args})
	if err != nil {
		c.o.Log.Warn("pr.get: no runs", "repo", repo, "err", err) //nolint:sloglint // the line stays as it was
		return latest
	}
	raw, _ := json.Marshal(a.Data)
	_ = json.Unmarshal(raw, &list)
	seen := map[any]bool{}
	for _, r := range list.Runs {
		if !seen[r["workflow"]] {
			seen[r["workflow"]] = true
			latest = append(latest, r)
		}
	}
	return latest
}

// Writes.

type prArgs struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Body   string `json:"body"`
	Method string `json:"method"`
}

// allowed refuses an agent with no right. A person is not limited.
func (c *Changes) allowed(who event.Actor, right func(settings.PRRights) bool, what string) error {
	if who.Type != event.ActorAgent || right(c.o.Settings.Now().Agents.PR) {
		return nil
	}
	return app.NotAllowed("Agents may not %s. Turn it on in Settings › Agents › Pull requests.", what)
}

// ships tells if each of the projects lets an agent merge.
func (c *Changes) ships(projects ...string) bool {
	set := c.o.Settings.Now()
	return !slices.ContainsFunc(projects, func(p string) bool { return !set.Project(p).Review.Ships() })
}

func codeHost(ctx context.Context, b *work.Board, repo string) (code.CodeHost, error) {
	owner, _, _ := strings.Cut(repo, "/")
	return work.Adapter[code.CodeHost](ctx, b, vendors.AccountID{Provider: "github", ID: owner})
}

// record adds the row of a write. The ids are those of code.ChangeRows, so the next read gives no second row.
func (c *Changes) record(ctx context.Context, who event.Actor, repo, key string, old, open, ended []code.ChangeRequest) {
	rows := code.ChangeRows(vendors.RowContext{Now: time.Now()}, "github", repo, old, open, ended,
		func(code.ChangeRequest) string { return key })
	for _, r := range rows {
		c.o.Board.Wrote(ctx, who, "", &r, vendors.VendorRefresh{})
	}
}

// reread starts a read of the repo after a write.
func (c *Changes) reread(ctx context.Context, who event.Actor, repo string) {
	c.o.Board.Wrote(ctx, who, "", nil, vendors.VendorRefresh{Repos: []string{repo}})
}

func (c *Changes) write(kind code.ChangeActionType) func(context.Context, app.Call) (app.Answer, error) {
	return func(ctx context.Context, call app.Call) (app.Answer, error) {
		var a prArgs
		if err := call.Decode(&a); err != nil {
			return app.Answer{}, err
		}
		change, err := changeOf(kind, a)
		if err != nil {
			return app.Answer{}, err
		}
		ref := fmt.Sprintf("%s#%d", a.Repo, a.Number)
		right, what, done := wordsOf(change, ref)
		if err := c.allowed(call.Who, right, what); err != nil {
			return app.Answer{}, err
		}
		_, repo, p, loaded := c.loaded(a.Repo, a.Number)
		key := ""
		if loaded {
			key = c.o.ItemOf(repo, p)
		}
		if kind == code.ChangeMerge {
			if err := c.mayMerge(call.Who, repo, key, ref); err != nil {
				return app.Answer{}, err
			}
			change.HeadSHA = p.HeadSHA
		}
		once := "" // a repeat of a comment must not add it again
		if kind == code.ChangeComment {
			once = "pr.comment " + ref + " " + a.Body
		}
		return c.o.Board.Finish(ctx, once, func(ctx context.Context) (app.Answer, error) {
			h, err := codeHost(ctx, c.o.Board, repo)
			if err != nil {
				return app.Answer{}, err
			}
			if err := h.Perform(ctx, code.ChangeRef{Repo: h.RepoRef(repo), Number: a.Number, URL: p.URL}, change); err != nil {
				return app.Answer{}, err
			}
			if state := map[code.ChangeActionType]string{code.ChangeMerge: "MERGED", code.ChangeClose: "CLOSED"}[kind]; loaded && state != "" {
				p.State = state
				c.record(ctx, call.Who, repo, key, nil, nil, []code.ChangeRequest{p})
			}
			c.reread(ctx, call.Who, repo)
			return app.Answer{Summary: done}, nil
		})
	}
}

// changeOf checks the args of a write and gives the change for the code host.
func changeOf(kind code.ChangeActionType, a prArgs) (code.ChangeAction, error) {
	change := code.ChangeAction{Type: kind, Body: a.Body}
	needsBody := kind == code.ChangeRequestChanges || kind == code.ChangeComment
	switch {
	case needsBody && (a.Repo == "" || a.Number == 0 || a.Body == ""):
		return change, app.NotAllowed("Give the repo, the PR number and the text.")
	case a.Repo == "" || a.Number == 0:
		return change, app.NotAllowed("Give the repo and the PR number.")
	case kind == code.ChangeMerge:
		change.Body, change.Method = "", cmp.Or(settings.MergeMethod(a.Method), settings.MethodSquash)
		if !slices.Contains(methods, change.Method) {
			return change, app.NotAllowed(badMethod)
		}
	case kind == code.ChangeClose:
		change.Body = ""
	}
	return change, nil
}

// wordsOf gives the right that change needs, its name in a refusal, and the answer after the change of ref.
func wordsOf(change code.ChangeAction, ref string) (right func(settings.PRRights) bool, what, done string) {
	right, what = func(r settings.PRRights) bool { return r.Review }, "review pull requests"
	switch change.Type {
	case code.ChangeApprove:
		done = ref + " is approved."
	case code.ChangeRequestChanges:
		done = "Changes are requested on " + ref + "."
	case code.ChangeComment:
		right, what, done = func(r settings.PRRights) bool { return r.Comment }, "comment on pull requests", "Comment added to "+ref+"."
	case code.ChangeMerge:
		right, what, done = func(r settings.PRRights) bool { return r.Merge }, "merge pull requests", fmt.Sprintf("%s is merged (%s).", ref, change.Method)
	case code.ChangeClose:
		right, what, done = func(r settings.PRRights) bool { return r.Close }, "close pull requests", ref+" is closed."
	}
	return right, what, done
}

// mayMerge refuses an agent when one project of the repo or of the item does not let an agent merge.
func (c *Changes) mayMerge(who event.Actor, repo, key, ref string) error {
	projects := c.o.Settings.Now().ProjectsOfRepo(repo)
	if i := strings.LastIndex(key, "-"); i > 0 {
		projects = append(projects, key[:i])
	}
	if who.Type == event.ActorAgent && !c.ships(projects...) {
		return app.NotAllowed("This project does not let an agent merge. A person merges %s on GitHub.", ref)
	}
	return nil
}

func (c *Changes) deleteBranch(ctx context.Context, call app.Call) (app.Answer, error) {
	var a prArgs
	if err := call.Decode(&a); err != nil {
		return app.Answer{}, err
	}
	if a.Repo == "" || a.Number == 0 {
		return app.Answer{}, app.NotAllowed("Give the repo and the PR number.")
	}
	if err := c.allowed(call.Who, func(r settings.PRRights) bool { return r.DeleteBranch }, "delete branches of pull requests"); err != nil {
		return app.Answer{}, err
	}
	_, repo, p, ok := c.loaded(a.Repo, a.Number)
	switch {
	case !ok:
		return app.Answer{}, noLoaded(a.Repo, a.Number)
	case strings.EqualFold(p.State, "open"):
		return app.Answer{}, app.NotAllowed("%s#%d is open. Merge or close it first.", a.Repo, a.Number)
	}
	return c.o.Board.Finish(ctx, "", func(ctx context.Context) (app.Answer, error) {
		h, err := codeHost(ctx, c.o.Board, repo)
		if err != nil {
			return app.Answer{}, err
		}
		d, ok := h.(code.BranchDeleter)
		if !ok {
			return app.Answer{}, app.NotAllowed("The code host of %s cannot delete branches.", repo)
		}
		if err := d.DeleteBranch(ctx, h.RepoRef(repo), p.HeadRefName); err != nil {
			return app.Answer{}, err
		}
		c.reread(ctx, call.Who, repo)
		return app.Answer{Summary: "Branch " + p.HeadRefName + " is deleted."}, nil
	})
}

// The hand-off of a review.

func (c *Changes) openAction(ctx context.Context, call app.Call) (app.Answer, error) {
	var a struct {
		openAsk
		Body *string `json:"body"` // an empty body is a body
	}
	if err := call.Decode(&a); err != nil {
		return app.Answer{}, err
	}
	if a.Body == nil {
		return app.Answer{}, app.NotAllowed(openNeeds)
	}
	a.openAsk.Body = *a.Body
	pr, err := c.openPR(ctx, call.Who, a.openAsk)
	if err != nil {
		return app.Answer{}, err
	}
	summary := fmt.Sprintf("PR #%d is open: %s", pr.Number, pr.URL)
	if pr.State == PRMerged {
		summary = fmt.Sprintf("PR #%d of %s is merged already.", pr.Number, pr.Repo)
	}
	return app.Answer{Summary: summary, Data: pr}, nil
}

// sameCommit tells if one of two commits is a prefix of the other: a short sha matches its full sha.
func sameCommit(a, b string) bool {
	return a != "" && b != "" && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}

// openPR opens the pull request of a pushed branch, or updates the open one. It links it to the item and sets the item
// to In review. A branch with a merged pull request at HeadSHA and no open one gives that one, and nothing changes.
func (c *Changes) openPR(ctx context.Context, who event.Actor, a openAsk) (ReviewPR, error) {
	a.Key = strings.ToUpper(strings.TrimSpace(a.Key))
	if a.Key == "" || a.Remote == "" || a.Branch == "" || a.Title == "" || a.HeadSHA == "" {
		return ReviewPR{}, app.NotAllowed(openNeeds)
	}
	m := githubRemote.FindStringSubmatch(strings.TrimSpace(a.Remote))
	if m == nil {
		return ReviewPR{}, app.NotAllowed("The remote %s is not on GitHub.", a.Remote)
	}
	repo := m[1] + "/" + m[2]
	it, err := c.o.Board.Item(a.Key)
	if err != nil {
		return ReviewPR{}, err
	}
	project := it.Project.Summary.Identifier
	set := c.o.Settings.Now()
	if !slices.ContainsFunc(set.ProjectsOfRepo(repo), func(p string) bool { return strings.EqualFold(p, project) }) {
		return ReviewPR{}, app.NotAllowed("Add %s in Project settings › Links › GitHub, or run: oversire project links %s --add %s", repo, project, repo)
	}
	draft := code.ChangeDraft{Head: a.Branch, Base: cmp.Or(a.Base, set.Project(project).Review.Bases[a.Folder]), Title: a.Title, Body: a.Body}
	ans, err := c.o.Board.Finish(ctx, "", func(ctx context.Context) (app.Answer, error) {
		return c.publish(ctx, who, it, repo, a, draft)
	})
	pr, _ := ans.Data.(ReviewPR)
	return pr, err
}

// publish updates or opens the pull request on the code host. Then it writes the rows and the item.
func (c *Changes) publish(ctx context.Context, who event.Actor, it work.Item, repo string, a openAsk,
	draft code.ChangeDraft) (app.Answer, error) {
	h, err := codeHost(ctx, c.o.Board, repo)
	if err != nil {
		return app.Answer{}, err
	}
	opener, canOpen := h.(code.ChangeOpener)
	branches, canList := h.(code.BranchDeleter)
	if !canOpen || !canList {
		return app.Answer{}, app.NotAllowed("The code host of %s cannot open pull requests.", repo)
	}
	made, fresh, err := openChange(ctx, opener, branches, h.RepoRef(repo), draft, a.HeadSHA)
	if vendors.Code(err) == "422" && strings.Contains(strings.ToLower(err.Error()), "head") {
		return app.Answer{}, fmt.Errorf("Push %s first.", a.Branch) //nolint:staticcheck // a person reads the text
	}
	if err != nil {
		return app.Answer{}, err
	}
	pr := ReviewPR{Repo: repo, Folder: a.Folder, Number: made.Number, URL: made.URL, Branch: a.Branch, Base: made.BaseRefName,
		HeadSHA: a.HeadSHA, State: PROpen}
	if made.State == "MERGED" {
		pr.State = PRMerged
		return app.Answer{Data: pr}, nil
	}
	// GitHub sets the head some seconds after the push: its answer can have the old one.
	made.HeadSHA = a.HeadSHA
	var old []code.ChangeRequest
	if !fresh {
		old = []code.ChangeRequest{{Number: made.Number, HeadSHA: "-"}} // any other head: the row says updated
	}
	c.record(ctx, who, repo, a.Key, old, []code.ChangeRequest{made}, nil)
	if fresh {
		c.itemWrite(ctx, who, "item.link", map[string]any{"key": a.Key, "url": made.URL, "title": fmt.Sprintf("PR #%d", made.Number)})
	}
	if status, ok := c.o.Board.Named(it, "review"); ok && it.Item.StatusOptionID != status.ID {
		c.itemWrite(ctx, who, "item.setStatus", map[string]any{"key": a.Key, "status": status.ID})
	}
	c.reread(ctx, who, repo)
	return app.Answer{Data: pr}, nil
}

// openChange updates the open pull request of the branch, gives the merged one at sha, or opens a new one.
func openChange(ctx context.Context, opener code.ChangeOpener, branches code.BranchDeleter, r vendors.RepoRef,
	draft code.ChangeDraft, sha string) (made code.ChangeRequest, fresh bool, err error) {
	all, err := branches.ChangesOfBranch(ctx, r, draft.Head)
	if err != nil {
		return made, false, err
	}
	if i := slices.IndexFunc(all, func(p code.ChangeRequest) bool { return p.State == "OPEN" }); i >= 0 {
		made, err = opener.UpdateChange(ctx, r, all[i].Number, draft)
		return made, false, err
	}
	// A merge stopped part way: this repo is merged at the pushed commit. A new pull request would fail.
	if i := slices.IndexFunc(all, func(p code.ChangeRequest) bool { return p.State == "MERGED" && sameCommit(p.HeadSHA, sha) }); i >= 0 {
		return all[i], false, nil
	}
	made, err = opener.OpenChange(ctx, r, draft)
	return made, true, err
}

// itemWrite runs a write of the item of a pull request. A failure does not undo the pull request.
func (c *Changes) itemWrite(ctx context.Context, who event.Actor, id string, args map[string]any) {
	raw, _ := json.Marshal(args)
	if _, err := c.o.Acts.Run(ctx, id, app.Call{Who: who, Args: raw}); err != nil {
		c.o.Log.Warn("review: no item write", "action", id, "key", args["key"], "err", err) //nolint:sloglint // the line stays as it was
	}
}

func (c *Changes) mergeAction(ctx context.Context, call app.Call) (app.Answer, error) {
	var a mergeAsk
	if err := call.Decode(&a); err != nil {
		return app.Answer{}, err
	}
	a.Method = cmp.Or(a.Method, c.projectMethod(a.Key))
	res, err := c.mergePR(ctx, call.Who, a)
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: fmt.Sprintf("PR #%d of %s is merged (%s).", a.Number, a.Repo, a.Method), Data: res}, nil
}

// projectMethod gives the merge method of the project of the item key.
func (c *Changes) projectMethod(key string) settings.MergeMethod {
	project := ""
	if i := strings.LastIndex(key, "-"); i > 0 {
		project = key[:i]
	}
	return c.o.Settings.Now().Project(project).Review.MergeMethod()
}

// mergePR merges one pull request of the review of a key, when its head is still HeadSHA. Then it records the merge,
// runs Landed and reads the repo again.
func (c *Changes) mergePR(ctx context.Context, who event.Actor, a mergeAsk) (LandResult, error) {
	a.Key = strings.ToUpper(strings.TrimSpace(a.Key))
	a.Method = cmp.Or(a.Method, c.projectMethod(a.Key))
	switch {
	case a.Key == "" || a.Repo == "" || a.Number == 0 || a.HeadSHA == "":
		return LandResult{}, app.NotAllowed("Give the key, the repo, the PR number and the head commit.")
	case !slices.Contains(methods, a.Method):
		return LandResult{}, app.NotAllowed(badMethod)
	}
	it, err := c.o.Board.Item(a.Key)
	if err != nil {
		return LandResult{}, err
	}
	if who.Type == event.ActorAgent && !c.ships(it.Project.Summary.Identifier) {
		return LandResult{}, app.NotAllowed("This project does not let an agent merge. A person merges PR #%d on GitHub.", a.Number)
	}
	ans, err := c.o.Board.Finish(ctx, "", func(ctx context.Context) (app.Answer, error) {
		res, err := c.merge(ctx, who, a)
		return app.Answer{Data: res}, err
	})
	res, _ := ans.Data.(LandResult)
	return res, err
}

func (c *Changes) merge(ctx context.Context, who event.Actor, a mergeAsk) (LandResult, error) {
	var listed ReviewPR
	for _, p := range c.o.Listed(ctx, a.Key) {
		if strings.EqualFold(p.Repo, a.Repo) && p.Number == a.Number {
			listed = p
		}
	}
	branch := cmp.Or(a.Branch, listed.Branch)
	if branch == "" {
		return LandResult{}, fmt.Errorf("OverSire does not know PR #%d. Run oversire review ready first.", a.Number) //nolint:staticcheck // a person reads the text
	}
	h, current, err := c.mergeable(ctx, a, branch)
	if err != nil {
		return LandResult{}, err
	}
	err = h.Perform(ctx, code.ChangeRef{Repo: h.RepoRef(a.Repo), Number: a.Number, URL: current.URL},
		code.ChangeAction{Type: code.ChangeMerge, Method: a.Method, HeadSHA: current.HeadSHA})
	switch {
	case slices.Contains([]string{"405", "409", "422"}, vendors.Code(err)):
		return LandResult{}, errors.New("Refused: " + err.Error()) //nolint:staticcheck // a person reads the text
	case err != nil:
		return LandResult{}, err
	}
	pr := ReviewPR{Repo: a.Repo, Folder: listed.Folder, Number: a.Number, URL: current.URL, Branch: branch, Base: current.BaseRefName,
		HeadSHA: current.HeadSHA, State: PRMerged}
	current.State = "MERGED"
	c.record(ctx, who, a.Repo, a.Key, nil, nil, []code.ChangeRequest{current})
	res := LandResult{Key: a.Key, Merged: true}
	if c.o.Landed != nil {
		landed, err := c.o.Landed(ctx, a.Key, pr, a.Caller)
		if err != nil {
			c.o.Log.Warn("review: the landing is not finished", "key", a.Key, "err", err) //nolint:sloglint // the line stays as it was
		}
		res = landed
	}
	c.reread(ctx, who, a.Repo)
	return res, nil
}

// mergeable reads the pull request of a from the code host. It gives it only when it is open and its head is the
// commit of a.
func (c *Changes) mergeable(ctx context.Context, a mergeAsk, branch string) (code.CodeHost, code.ChangeRequest, error) {
	var none code.ChangeRequest
	h, err := codeHost(ctx, c.o.Board, a.Repo)
	if err != nil {
		return nil, none, err
	}
	branches, ok := h.(code.BranchDeleter)
	if !ok {
		return nil, none, app.NotAllowed("The code host of %s cannot merge pull requests.", a.Repo)
	}
	all, err := branches.ChangesOfBranch(ctx, h.RepoRef(a.Repo), branch)
	if err != nil {
		return nil, none, err
	}
	i := slices.IndexFunc(all, func(p code.ChangeRequest) bool { return p.Number == a.Number })
	if i < 0 {
		return nil, none, fmt.Errorf("GitHub has no PR #%d in %s.", a.Number, a.Repo) //nolint:staticcheck // a person reads the text
	}
	current := all[i]
	switch {
	case current.State == "MERGED":
		return nil, none, fmt.Errorf("PR #%d of %s is merged already.", a.Number, a.Repo) //nolint:staticcheck // a person reads the text
	case current.State != "OPEN":
		return nil, none, fmt.Errorf("PR #%d of %s is %s.", a.Number, a.Repo, strings.ToLower(current.State)) //nolint:staticcheck // a person reads the text
	case !sameCommit(current.HeadSHA, a.HeadSHA):
		return nil, none, fmt.Errorf("The PR head moved: GitHub has %s, the review has %.7s. Run oversire review ready again.", //nolint:staticcheck // a person reads the text
			cmp.Or(fmt.Sprintf("%.7s", current.HeadSHA), "no commit"), a.HeadSHA)
	}
	return h, current, nil
}
