package views

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/internal/vendors"
)

// Search finds one text in the loaded work, then in the trackers and the code hosts.
type Search struct {
	b        *twork.Board
	docs     loadedDocs
	repos    repoAdapters
	sessions *session.Book
	wait     time.Duration
}

// NewSearch makes the search. wait is the longest wait for one service; 0 is 8 s.
func NewSearch(b *twork.Board, d loadedDocs, repos repoAdapters, sessions *session.Book, wait time.Duration) *Search {
	return &Search{b: b, docs: d, repos: repos, sessions: sessions, wait: cmp.Or(wait, 8*time.Second)}
}

// Actions gives the entries of the table.
func (s *Search) Actions() []app.Action {
	return []app.Action{{ID: "search.all", Title: "Search", Kind: app.ActionRead, Command: "item search", Run: s.all,
		Help: "Searches items, pull requests, CI runs and agent sessions for the text. The results come grouped by source.",
		Args: []app.ActionArg{{Name: "query", Type: app.ArgString, Help: "The text.", Required: true},
			{Name: "project", Type: app.ArgString, Help: "The project identifier, for example OVERSIRE."},
			{Name: "limit", Type: app.ArgInt, Help: "Results for each source, at most 25. Default 10."}}}}
}

type row = map[string]any

// remote is one remote search: all projects of a tracker account, or one owner of a code host.
type remote struct {
	group, name string
	fetch       func(context.Context) ([]row, error)
}

func (s *Search) all(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Query   string `json:"query"`
		Project string `json:"project"`
		Limit   *int   `json:"limit"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return app.Answer{}, app.NotAllowed("The query is empty.")
	}
	projects, err := s.b.Projects()
	if in.Project != "" {
		var p twork.Snap
		p, err = s.b.Project(in.Project)
		projects = []twork.Snap{p}
	}
	if err != nil {
		return app.Answer{}, err
	}

	h := &hits{query: query, lower: strings.ToLower(query), limit: min(25, twork.LimitOf(in.Limit, 10)),
		groups: map[string][]row{"items": {}, "prs": {}, "runs": {}, "sessions": {}}}
	// The loaded hits come first.
	accounts, refs := h.items(projects)
	owners, hosts := s.repoHits(h)
	s.sessionHits(h)

	sources := append(s.itemSources(ctx, h, accounts, refs), changeSources(h, owners, hosts)...)
	found, slow := s.gather(ctx, sources)
	h.join(sources, found)
	return h.answer(s.wait, slow), nil
}

// hits are the rows of a search for query, at most limit in each group.
type hits struct {
	query, lower string
	limit        int
	groups       map[string][]row
}

func (h *hits) match(texts ...string) bool {
	return slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(strings.ToLower(t), h.lower) })
}

func (h *hits) add(group string, r row) {
	if len(h.groups[group]) < h.limit {
		h.groups[group] = append(h.groups[group], r)
	}
}

// items adds the loaded items. It gives the tracker accounts of the projects, and the projects of each account.
func (h *hits) items(projects []twork.Snap) ([]vendors.AccountID, map[vendors.AccountID][]session.ProjectRef) {
	accounts, refs := []vendors.AccountID{}, map[vendors.AccountID][]session.ProjectRef{}
	for _, p := range projects {
		ref := p.Summary.Ref
		if refs[ref.Account] == nil {
			accounts = append(accounts, ref.Account)
		}
		refs[ref.Account] = append(refs[ref.Account], ref)
		for _, i := range p.Items {
			if h.match(i.Key, i.Title) {
				o, _ := p.Option(i.StatusOptionID)
				h.add("items", row{"key": i.Key, "title": i.Title, "status": o.Name})
			}
		}
	}
	return accounts, refs
}

// repoHits adds the loaded pull requests and runs. It gives the owners of the repos, and one code host for each owner.
func (s *Search) repoHits(h *hits) ([]string, map[string]code.CodeHost) {
	owners, hosts := []string{}, map[string]code.CodeHost{}
	for _, repo := range s.docs.TrackedRepos(s.b.Options().Settings.Now()) {
		owner, _, _ := strings.Cut(repo, "/")
		if host, ok := s.repos.Host(repo); ok && hosts[strings.ToLower(owner)] == nil {
			owners, hosts[strings.ToLower(owner)] = append(owners, owner), host
		}
		prs, _ := s.docs.Changes(repo)
		for _, p := range prs {
			if h.match(p.Title, p.HeadRefName, "#"+strconv.Itoa(p.Number)) {
				h.add("prs", row{"repo": repo, "number": p.Number, "title": p.Title, "state": p.State, "url": p.URL})
			}
		}
		runs, _ := s.docs.Runs(repo)
		for _, r := range runs {
			if h.match(r.DisplayTitle, r.HeadBranch, r.WorkflowName, r.Name) {
				h.add("runs", row{"repo": repo, "id": r.ID, "title": r.DisplayTitle, "branch": r.HeadBranch, "status": cmp.Or(r.Conclusion, r.Status)})
			}
		}
	}
	return owners, hosts
}

func (s *Search) sessionHits(h *hits) {
	open := s.sessions.All()
	slices.SortStableFunc(open, func(x, y session.DaemonSession) int { return strings.Compare(x.Key, y.Key) })
	for _, a := range open {
		if a.Key != "" && h.match(a.Key, a.Prompt, a.LastMessage, a.Repo) {
			h.add("sessions", row{"key": a.Key, "agent": a.Harness, "phase": a.State, "repo": a.Repo})
		}
	}
}

// itemSources gives one remote search for each tracker account that can search.
func (s *Search) itemSources(ctx context.Context, h *hits, accounts []vendors.AccountID, refs map[vendors.AccountID][]session.ProjectRef) []remote {
	var sources []remote
	for _, account := range accounts {
		name := account.Provider + "/" + account.ID
		t, err := s.b.Tracker(ctx, account)
		if err != nil {
			sources = append(sources, remote{"items", name, func(context.Context) ([]row, error) { return nil, err }})
			continue
		}
		if searcher, ok := t.(source.ItemSearcher); ok {
			sources = append(sources, remote{"items", name, func(ctx context.Context) ([]row, error) {
				items, err := searcher.SearchItems(ctx, h.query, refs[account], h.limit)
				var out []row
				for _, i := range items {
					out = append(out, row{"key": i.Key, "title": i.Title})
				}
				return out, err
			}})
		}
	}
	return sources
}

// changeSources gives one remote search for each owner whose code host can search.
func changeSources(h *hits, owners []string, hosts map[string]code.CodeHost) []remote {
	var sources []remote
	for _, owner := range owners {
		host := hosts[strings.ToLower(owner)]
		if searcher, ok := host.(code.ChangeSearcher); ok {
			sources = append(sources, remote{"prs", host.Account().Provider + "/" + owner, func(ctx context.Context) ([]row, error) {
				prs, err := searcher.SearchChanges(ctx, h.query, h.limit)
				var out []row
				for _, p := range prs {
					out = append(out, row{"number": p.Number, "title": p.Title, "state": p.State, "url": p.URL})
				}
				return out, err
			}})
		}
	}
	return sources
}

// join adds the remote rows that are not loaded: an item joins by its key, a pull request by its URL.
func (h *hits) join(sources []remote, found [][]row) {
	same := map[string]string{"items": "key", "prs": "url"}
	for n, src := range sources {
		field := same[src.group]
		for _, r := range found[n] {
			if !slices.ContainsFunc(h.groups[src.group], func(have row) bool { return have[field] == r[field] }) {
				h.add(src.group, r)
			}
		}
	}
}

// answer counts the rows and names the sources that are slow or failed.
func (h *hits) answer(wait time.Duration, slow []row) app.Answer {
	n, data := 0, map[string]any{}
	for name, list := range h.groups {
		n, data[name] = n+len(list), list
	}
	summary := fmt.Sprintf("%d results for %q.", n, h.query)
	if n == 1 {
		summary = fmt.Sprintf("1 result for %q.", h.query)
	}
	if len(slow) > 0 {
		data["slow"] = slow
		named := func(reason string) string {
			var out []string
			for _, r := range slow {
				if r["reason"] == reason {
					out = append(out, fmt.Sprintf("%s (%s)", r["source"], r["group"]))
				}
			}
			return strings.Join(out, ", ")
		}
		if list := named("timeout"); list != "" {
			summary += fmt.Sprintf(" No answer in %d s from: %s.", int(wait.Seconds()), list)
		}
		if list := named("error"); list != "" {
			summary += fmt.Sprintf(" Failed: %s.", list)
		}
	}
	return app.Answer{Summary: summary, Data: data}
}

// gather runs the sources at the same time. The rows come in source order. A source that fails or is not done
// in time gives no rows and is named in slow.
func (s *Search) gather(ctx context.Context, sources []remote) ([][]row, []row) {
	ctx, cancel := context.WithTimeout(vendors.WithUser(ctx), s.wait)
	defer cancel()
	type result struct {
		rows []row
		err  error
	}
	done := make([]chan result, len(sources))
	for n, src := range sources {
		done[n] = make(chan result, 1)
		go func() {
			rows, err := src.fetch(ctx)
			done[n] <- result{rows, err}
		}()
	}
	rows, slow := make([][]row, len(sources)), []row{}
	for n, src := range sources {
		var r result
		select {
		case r = <-done[n]:
		case <-ctx.Done():
			select {
			case r = <-done[n]:
			default:
				r.err = ctx.Err()
			}
		}
		if r.err == nil {
			rows[n] = r.rows
			continue
		}
		reason := "error"
		if errors.Is(r.err, context.DeadlineExceeded) {
			reason = "timeout"
		}
		slow = append(slow, row{"group": src.group, "source": src.name, "reason": reason})
	}
	return rows, slow
}
