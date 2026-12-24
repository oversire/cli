package github

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const vendorID = "github"

// CodeHost is one GitHub owner: a user or an org.
type CodeHost struct {
	client  *Client
	account provider.Account // its id is the owner

	mu   sync.Mutex
	last map[string]lastChanges // by repo path
}

// New does no I/O.
func New(a provider.Account, env provider.Env) *CodeHost {
	a.ID = wire.AccountID{Provider: vendorID, ID: cmp.Or(a.Values["owner"], a.ID.ID)}
	return &CodeHost{client: NewClient(env), account: a, last: map[string]lastChanges{}}
}

func (h *CodeHost) ID() string              { return vendorID }
func (h *CodeHost) Account() wire.AccountID { return h.account.ID }
func (h *CodeHost) Flags() []provider.Capability {
	return []provider.Capability{provider.CapChangeActions}
}

func (h *CodeHost) PollPolicy() provider.PollPolicy {
	return provider.PollPolicy{MinInterval: 15 * time.Second, RequestsPerHour: 5000}
}

func (h *CodeHost) Probe(ctx context.Context) (provider.Identity, error) {
	return h.client.Identity(ctx)
}

func (h *CodeHost) RepoRef(path string) wire.RepoRef {
	return wire.RepoRef{Account: h.account.ID, Path: path, URL: "https://github.com/" + path}
}

const reposQuery = `query($login: String!, $after: String) { repositoryOwner(login: $login) {
  repositories(first: 100, after: $after, ownerAffiliations: OWNER, isArchived: false) {
    nodes { nameWithOwner isPrivate } pageInfo { hasNextPage endCursor } } } }`

// Repos gives at most 2,000 repositories.
func (h *CodeHost) Repos(ctx context.Context) ([]provider.Repo, error) {
	out := []provider.Repo{}
	vars := map[string]any{"login": h.account.ID.ID}
	for range 20 {
		var data struct {
			RepositoryOwner *struct {
				Repositories struct {
					Nodes []struct {
						NameWithOwner string `json:"nameWithOwner"`
						IsPrivate     bool   `json:"isPrivate"`
					} `json:"nodes"`
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
				} `json:"repositories"`
			} `json:"repositoryOwner"`
		}
		if err := h.client.graphQL(ctx, reposQuery, vars, &data); err != nil {
			return nil, err
		}
		if data.RepositoryOwner == nil {
			return nil, &provider.Error{Kind: provider.ErrNotFound}
		}
		page := data.RepositoryOwner.Repositories
		for _, n := range page.Nodes {
			out = append(out, provider.Repo{Ref: h.RepoRef(n.NameWithOwner), Private: n.IsPrivate})
		}
		if !page.PageInfo.HasNextPage {
			break
		}
		vars["after"] = page.PageInfo.EndCursor
	}
	slices.SortFunc(out, func(x, y provider.Repo) int {
		return strings.Compare(strings.ToLower(x.Ref.Path), strings.ToLower(y.Ref.Path))
	})
	return out, nil
}

// Owners gives the user of the gh login and its orgs, at most 2,000.
func (h *CodeHost) Owners(ctx context.Context) (string, []string, error) {
	me, err := h.client.Identity(ctx)
	if err != nil {
		return "", nil, err
	}
	orgs := []string{}
	for page := 1; page <= 20; page++ {
		var list []struct {
			Login string `json:"login"`
		}
		if err := h.client.Get(ctx, fmt.Sprintf("user/orgs?per_page=100&page=%d", page), &list); err != nil {
			return "", nil, err
		}
		for _, o := range list {
			orgs = append(orgs, o.Login)
		}
		if len(list) < 100 {
			break
		}
	}
	return me.Person.Login, orgs, nil
}

func (h *CodeHost) CommitMessage(ctx context.Context, r wire.RepoRef, sha string) (string, error) {
	var c struct {
		Commit struct {
			Message *string `json:"message"`
		} `json:"commit"`
	}
	if err := h.client.Get(ctx, "repos/"+r.Path+"/commits/"+sha, &c); err != nil {
		return "", err
	}
	if c.Commit.Message == nil {
		return "", provider.Decoding("no commit message")
	}
	return strings.TrimSpace(*c.Commit.Message), nil
}

// CommitFiles gives the first 300 files of the commit, the first page of the API.
func (h *CodeHost) CommitFiles(ctx context.Context, r wire.RepoRef, sha string) ([]string, error) {
	var c struct {
		Files []struct {
			Filename string `json:"filename"`
		} `json:"files"`
	}
	if err := h.client.Get(ctx, "repos/"+r.Path+"/commits/"+sha, &c); err != nil {
		return nil, err
	}
	out := make([]string, len(c.Files))
	for i, f := range c.Files {
		out[i] = f.Filename
	}
	return out, nil
}

// Perform makes one REST call. It does not send the call again after an error.
func (h *CodeHost) Perform(ctx context.Context, c wire.ChangeRef, a wire.ChangeAction) error {
	pull := fmt.Sprintf("repos/%s/pulls/%d", c.Repo.Path, c.Number)
	method, path := http.MethodPost, pull+"/reviews"
	body := map[string]string{"body": a.Body}
	switch a.Type {
	case wire.ChangeApprove:
		body["event"] = "APPROVE"
		if a.Body == "" {
			delete(body, "body")
		}
	case wire.ChangeRequestChanges:
		body["event"] = "REQUEST_CHANGES"
	case wire.ChangeComment:
		path = fmt.Sprintf("repos/%s/issues/%d/comments", c.Repo.Path, c.Number)
	case wire.ChangeMerge:
		// GitHub uses its default method for an empty one.
		if !slices.Contains([]wire.MergeMethod{wire.MethodMerge, wire.MethodSquash, wire.MethodRebase}, a.Method) {
			return provider.Vendor("method", fmt.Sprintf("Unknown merge method %q", a.Method))
		}
		method, path, body = http.MethodPut, pull+"/merge", map[string]string{"merge_method": string(a.Method)}
		if a.HeadSHA != "" {
			body["sha"] = a.HeadSHA // GitHub answers 409 when the head moved
		}
	case wire.ChangeClose:
		method, path, body = http.MethodPatch, pull, map[string]string{"state": "closed"}
	default:
		return provider.Vendor("action", fmt.Sprintf("Unknown action %q", a.Type))
	}
	return h.client.Send(ctx, method, path, body, nil)
}

// ChangesOfBranch gives the 20 newest pull requests of a branch, in all states.
func (h *CodeHost) ChangesOfBranch(ctx context.Context, r wire.RepoRef, branch string) ([]provider.ChangeRequest, error) {
	owner, _, _ := strings.Cut(r.Path, "/")
	var rows []restPull
	path := "repos/" + r.Path + "/pulls?state=all&per_page=20&head=" + url.QueryEscape(owner+":"+branch)
	if err := h.client.Get(ctx, path, &rows); err != nil {
		return nil, err
	}
	out := []provider.ChangeRequest{}
	for _, p := range rows {
		if p.Number != 0 {
			out = append(out, p.change())
		}
	}
	return out, nil
}

// DeleteBranch gives no error when the branch is gone.
func (h *CodeHost) DeleteBranch(ctx context.Context, r wire.RepoRef, name string) error {
	// A "#" or a "?" in a name must not end the path.
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	err := h.client.Send(ctx, "DELETE", "repos/"+r.Path+"/git/refs/heads/"+strings.Join(parts, "/"), nil, nil)
	if errors.Is(err, provider.ErrNotFound) || provider.Code(err) == "422" ||
		err != nil && strings.Contains(err.Error(), "Reference does not exist") {
		return nil
	}
	return err
}

// Checks gives the check runs of other apps and the commit statuses. The runs of GitHub Actions are CI runs.
func (h *CodeHost) Checks(ctx context.Context, r wire.RepoRef, sha string) ([]wire.CICheck, error) {
	var runs struct {
		CheckRuns []struct {
			Name string `json:"name"`
			App  struct {
				Slug string `json:"slug"`
			} `json:"app"`
			Status      string `json:"status"`
			Conclusion  string `json:"conclusion"`
			URL         string `json:"html_url"`
			StartedAt   string `json:"started_at"`
			CompletedAt string `json:"completed_at"`
		} `json:"check_runs"`
	}
	var statuses struct {
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			URL       string `json:"target_url"`
			CreatedAt string `json:"created_at"`
			UpdatedAt string `json:"updated_at"`
		} `json:"statuses"`
	}
	commit := "repos/" + r.Path + "/commits/" + sha
	if err := h.client.Get(ctx, commit+"/check-runs?per_page=100", &runs); err != nil {
		return nil, err
	}
	if err := h.client.Get(ctx, commit+"/status", &statuses); err != nil {
		return nil, err
	}
	out := []wire.CICheck{}
	for _, c := range runs.CheckRuns {
		if c.App.Slug == "github-actions" {
			continue
		}
		out = append(out, wire.CICheck{Name: c.Name, App: c.App.Slug, Kind: wire.CICheckRun, State: checkState(c.Status, c.Conclusion),
			Conclusion: c.Conclusion, URL: c.URL, StartedAt: c.StartedAt, CompletedAt: c.CompletedAt})
	}
	for _, s := range statuses.Statuses {
		c := wire.CICheck{Name: s.Context, Kind: wire.CICheckStatus, State: wire.CICheckPending, URL: s.URL, StartedAt: s.CreatedAt}
		switch s.State {
		case "success":
			c.State = wire.CICheckSuccess
		case "failure", "error":
			c.State = wire.CICheckFailure
		}
		if c.State != wire.CICheckPending {
			c.Conclusion, c.CompletedAt = s.State, s.UpdatedAt
		}
		out = append(out, c)
	}
	return out, nil
}

func checkState(status, conclusion string) wire.CICheckState {
	switch status {
	case "completed":
		switch conclusion {
		case "success":
			return wire.CICheckSuccess
		case "failure", "timed_out", "action_required", "startup_failure":
			return wire.CICheckFailure
		case "cancelled":
			return wire.CICheckCancelled
		case "skipped":
			return wire.CICheckSkipped
		}
		return wire.CICheckNeutral
	case "in_progress":
		return wire.CICheckRunning
	}
	return wire.CICheckPending
}

// ChangeFiles gives at most 3,000 files, the limit of GitHub.
func (h *CodeHost) ChangeFiles(ctx context.Context, c wire.ChangeRef) ([]provider.ChangeFile, error) {
	out := []provider.ChangeFile{}
	for page := 1; page <= 30; page++ {
		var rows []struct {
			Filename  string  `json:"filename"`
			Previous  string  `json:"previous_filename"`
			Status    string  `json:"status"`
			Additions int     `json:"additions"`
			Deletions int     `json:"deletions"`
			Patch     *string `json:"patch"`
		}
		path := fmt.Sprintf("repos/%s/pulls/%d/files?per_page=100&page=%d", c.Repo.Path, c.Number, page)
		if err := h.client.Get(ctx, path, &rows); err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.Filename == "" {
				continue
			}
			f := provider.ChangeFile{Path: row.Filename, Status: wire.FileModified, Added: row.Additions, Removed: row.Deletions,
				Binary: row.Patch == nil && row.Additions+row.Deletions == 0, Patch: row.Patch}
			switch row.Status {
			case "added", "copied":
				f.Status = wire.FileAdded
			case "removed":
				f.Status = wire.FileDeleted
			case "renamed":
				f.Status, f.OldPath = wire.FileRenamed, row.Previous
			}
			out = append(out, f)
		}
		if len(rows) < 100 {
			break
		}
	}
	return out, nil
}

// Collaborators gives the first 100 users with access, with no bots. GitHub gives no name here.
func (h *CodeHost) Collaborators(ctx context.Context, r wire.RepoRef) ([]wire.PersonRef, error) {
	var rows []struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
		Type  string `json:"type"`
	}
	if err := h.client.Get(ctx, "repos/"+r.Path+"/collaborators?per_page=100", &rows); err != nil {
		return nil, err
	}
	out := []wire.PersonRef{}
	for _, u := range rows {
		if u.Login != "" && u.Type != "Bot" {
			out = append(out, wire.PersonRef{ID: strconv.FormatInt(u.ID, 10), Name: u.Login, Login: u.Login})
		}
	}
	return out, nil
}

// SearchChanges finds the pull requests of the owner that match each word. A row has no branches.
func (h *CodeHost) SearchChanges(ctx context.Context, query string, limit int) ([]provider.ChangeRequest, error) {
	out := []provider.ChangeRequest{}
	words := strings.Fields(query)
	if len(words) == 0 || limit <= 0 {
		return out, nil
	}
	args := []string{"search", "prs", "--owner", h.account.ID.ID, "--limit", strconv.Itoa(min(limit, 100)),
		"--json", "number,title,state,author,url,createdAt,updatedAt,isDraft,labels,body", "--"}
	stdout, err := h.client.cli(ctx, append(args, words...)...)
	if err != nil {
		return nil, err
	}
	var rows []searchPull
	if err := decode("gh search", stdout, &rows); err != nil {
		return nil, err
	}
	for _, p := range rows {
		if p.Number != 0 {
			out = append(out, p.change())
		}
	}
	return out, nil
}

// Poll reads the changed pull requests of the one repository of the account.
func (h *CodeHost) Poll(ctx context.Context, since provider.Cursor) (provider.EventPage, error) {
	repo, err := AccountRepo(h.account)
	if err != nil {
		return provider.EventPage{}, err
	}
	// More than 30 changes between two polls lose the oldest ones.
	path := "repos/" + repo + "/pulls?state=all&sort=updated&direction=desc&per_page=30"
	return h.client.PollList(ctx, path, since, func(body []byte, after time.Time) (Listing, error) {
		var rows []restPull
		if err := decode(path, body, &rows); err != nil {
			return Listing{}, err
		}
		return h.listing(h.RepoRef(repo), rows, after), nil
	})
}

func (h *CodeHost) listing(repo wire.RepoRef, rows []restPull, after time.Time) Listing {
	var l Listing
	for _, p := range rows {
		at, err := time.Parse(time.RFC3339, p.UpdatedAt)
		if err != nil || p.Number == 0 {
			continue
		}
		if at.After(l.Newest) {
			l.Newest = at
		}
		if !at.After(after) {
			continue
		}
		action := p.action(at)
		l.Events = append(l.Events, wire.ProviderEvent{
			ID:     fmt.Sprintf("github-%s#%d-%s-%d", repo.Path, p.Number, action, at.Unix()),
			Schema: 1, Provider: vendorID, Account: h.account.ID, Kind: "change", Action: action,
			Subject: wire.ChangeSubject(wire.ChangeRef{Repo: repo, Number: p.Number, URL: p.URL}), At: at,
			Summary: &wire.EventSummary{Title: p.Title, Status: p.State, Actor: p.User.Login},
		})
	}
	return l
}

func (p restPull) action(at time.Time) string {
	switch created, err := time.Parse(time.RFC3339, p.CreatedAt); {
	case p.MergedAt != "":
		return "merged"
	case p.State == "closed":
		return "closed"
	case err == nil && math.Abs(at.Sub(created).Seconds()) < 1:
		return "opened"
	}
	return "updated"
}
