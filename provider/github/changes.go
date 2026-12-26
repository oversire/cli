package github

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// searchLag is how late the search index of GitHub can be.
const searchLag = 10 * time.Minute

// lastChanges saves calls. No result depends on it.
type lastChanges struct {
	etag   string
	open   []restPull // the REST list of etag
	filter provider.ChangeFilter
	out    []provider.ChangeRequest
	at     time.Time
}

// Changes gives the review requests first, then the own pull requests.
// A 304 on the open list keeps the last result for searchLag. Reviews and checks do not change that list.
func (h *CodeHost) Changes(ctx context.Context, r wire.RepoRef, f provider.ChangeFilter) ([]provider.ChangeRequest, error) {
	h.mu.Lock()
	last := h.last[r.Path]
	h.mu.Unlock()

	var open []restPull
	answer, listErr := h.client.GetIf(ctx, "repos/"+r.Path+"/pulls?state=open&per_page=100", last.etag, &open)
	if ctx.Err() != nil || errors.Is(listErr, provider.ErrRateLimited) {
		return nil, cmp.Or(ctx.Err(), listErr)
	}
	if answer.Status == http.StatusNotModified {
		if !provider.IsUser(ctx) && last.filter == f && h.client.env.Now().Sub(last.at) < searchLag {
			return slices.Clone(last.out), nil
		}
		open = last.open
	}

	limit := min(100, max(1, cmp.Or(f.Limit, 50)))
	out := []provider.ChangeRequest{}
	young := false // the search can lack a pull request of this age, so keep no result
	if f.Mine || f.ReviewRequested {
		login, err := h.search(ctx, r.Path, f, limit, &out)
		if err != nil {
			return nil, err
		}
		young = h.addListed(open, login, f, &out)
		out = out[:min(len(out), limit)]
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if answer.ETag == "" || young { // an error of the list gives no ETag
		delete(h.last, r.Path)
	} else {
		h.last[r.Path] = lastChanges{etag: answer.ETag, open: open, filter: f, out: slices.Clone(out), at: h.client.env.Now()}
	}
	return out, nil
}

// addListed adds to out what the late search lacks, from the REST list. With no login, it cannot tell whose a row is.
// It tells if the list has a pull request that the search can lack.
func (h *CodeHost) addListed(open []restPull, login string, f provider.ChangeFilter, out *[]provider.ChangeRequest) (young bool) {
	for _, p := range open {
		if p.Number == 0 || p.Draft && !f.IncludeDrafts || listed(*out, p.Number) {
			continue
		}
		own, wanted := p.whose(login, f)
		if login != "" && !wanted {
			continue
		}
		created, err := time.Parse(time.RFC3339, p.CreatedAt)
		young = young || err == nil && h.client.env.Now().Sub(created) < searchLag
		if wanted {
			c := p.change()
			c.Mine = own
			*out = append(*out, c)
		}
	}
	return young
}

// whose tells if the pull request is of login, and if f asks for it. Both are false with no login.
func (p restPull) whose(login string, f provider.ChangeFilter) (own, wanted bool) {
	own = login != "" && p.User.Login == login
	requested := login != "" && slices.ContainsFunc(p.Reviewers, func(u restUser) bool { return u.Login == login })
	return own, f.Mine && own || f.ReviewRequested && requested
}

func listed(list []provider.ChangeRequest, number int) bool {
	return slices.ContainsFunc(list, func(c provider.ChangeRequest) bool { return c.Number == number })
}

const changesQuery = `query($review: String!, $mine: String!, $n: Int!, $withReview: Boolean!, $withMine: Boolean!) {
  viewer { login }
  review: search(query: $review, type: ISSUE, first: $n) @include(if: $withReview) { nodes { ...pull } }
  mine: search(query: $mine, type: ISSUE, first: $n) @include(if: $withMine) { nodes { ...pull } } }
fragment pull on PullRequest {
  number title state author { login } headRefName headRefOid baseRefName url createdAt updatedAt reviewDecision
  additions deletions isDraft labels(first: 20) { nodes { name color } } body }`

// search adds the results of the two searches to out, and gives the login of the user.
func (h *CodeHost) search(ctx context.Context, repo string, f provider.ChangeFilter, n int, out *[]provider.ChangeRequest) (string, error) {
	query := func(who string) string {
		q := []string{"repo:" + repo, "is:pr", "is:open", who}
		if !f.IncludeDrafts {
			q = append(q, "draft:false")
		}
		return strings.Join(q, " ")
	}
	type found struct {
		Nodes []graphPull `json:"nodes"`
	}
	var data struct {
		Viewer restUser `json:"viewer"`
		Review found    `json:"review"`
		Mine   found    `json:"mine"`
	}
	err := h.client.graphQL(ctx, changesQuery, map[string]any{
		"review": query("review-requested:@me"), "mine": query("author:@me"), "n": n,
		"withReview": f.ReviewRequested, "withMine": f.Mine,
	}, &data)
	if err != nil {
		return "", err
	}
	for i, list := range []found{data.Review, data.Mine} {
		for _, p := range list.Nodes {
			// An empty node has no number.
			if p.Number != 0 && !listed(*out, p.Number) {
				c := p.change()
				c.Mine = i == 1
				*out = append(*out, c)
			}
		}
	}
	return data.Viewer.Login, nil
}

type restUser struct {
	Login string `json:"login"`
}

// restPull is a pull request of the REST API. It has no review decision, no line counts and no labels here.
type restPull struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	State     string     `json:"state"` // "open" or "closed"
	User      restUser   `json:"user"`
	Reviewers []restUser `json:"requested_reviewers"`
	Head      struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	URL       string `json:"html_url"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	MergedAt  string `json:"merged_at"`
	MergeSHA  string `json:"merge_commit_sha"`
	Draft     bool   `json:"draft"`
	Body      string `json:"body"`
}

func (p restPull) change() provider.ChangeRequest {
	c := provider.ChangeRequest{
		Number: p.Number, Title: p.Title, State: "CLOSED", Author: author(p.User.Login),
		HeadRefName: p.Head.Ref, BaseRefName: p.Base.Ref, URL: p.URL, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		IsDraft: p.Draft, Labels: []provider.ChangeLabel{}, Body: p.Body, HeadSHA: p.Head.SHA,
	}
	switch {
	case p.MergedAt != "":
		// GitHub gives a test merge commit for an open one.
		c.State, c.MergeSHA = "MERGED", p.MergeSHA
	case p.State == "open":
		c.State = "OPEN"
	}
	return c
}

// graphPull is a node of the GraphQL search.
type graphPull struct {
	Number         int      `json:"number"`
	Title          string   `json:"title"`
	State          string   `json:"state"`
	Author         restUser `json:"author"`
	HeadRefName    string   `json:"headRefName"`
	HeadRefOid     string   `json:"headRefOid"`
	BaseRefName    string   `json:"baseRefName"`
	URL            string   `json:"url"`
	CreatedAt      string   `json:"createdAt"`
	UpdatedAt      string   `json:"updatedAt"`
	ReviewDecision string   `json:"reviewDecision"`
	Additions      int      `json:"additions"`
	Deletions      int      `json:"deletions"`
	IsDraft        bool     `json:"isDraft"`
	Labels         struct {
		Nodes []provider.ChangeLabel `json:"nodes"`
	} `json:"labels"`
	Body string `json:"body"`
}

func (p graphPull) change() provider.ChangeRequest {
	return provider.ChangeRequest{
		Number: p.Number, Title: p.Title, State: p.State, Author: author(p.Author.Login),
		HeadRefName: p.HeadRefName, BaseRefName: p.BaseRefName, URL: p.URL, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		ReviewDecision: p.ReviewDecision, Additions: p.Additions, Deletions: p.Deletions, IsDraft: p.IsDraft,
		Labels: append([]provider.ChangeLabel{}, p.Labels.Nodes...), Body: p.Body, HeadSHA: p.HeadRefOid,
	}
}

// searchPull is a row of "gh search prs".
type searchPull struct {
	Number    int                    `json:"number"`
	Title     string                 `json:"title"`
	State     string                 `json:"state"`
	Author    restUser               `json:"author"`
	URL       string                 `json:"url"`
	CreatedAt string                 `json:"createdAt"`
	UpdatedAt string                 `json:"updatedAt"`
	IsDraft   bool                   `json:"isDraft"`
	Labels    []provider.ChangeLabel `json:"labels"`
	Body      string                 `json:"body"`
}

func (p searchPull) change() provider.ChangeRequest {
	return provider.ChangeRequest{
		Number: p.Number, Title: p.Title, State: strings.ToUpper(p.State), Author: author(p.Author.Login), URL: p.URL,
		CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, IsDraft: p.IsDraft,
		Labels: append([]provider.ChangeLabel{}, p.Labels...), Body: p.Body,
	}
}

// author gives "ghost" for an author that is gone, as GitHub does.
func author(login string) provider.ChangeAuthor {
	return provider.ChangeAuthor{Login: cmp.Or(login, "ghost")}
}
