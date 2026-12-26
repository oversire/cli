package work

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/session"
	twork "github.com/oversire/cli/internal/tracker/work"
	"github.com/oversire/cli/poll/docs"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// Search finds one text in the loaded work, then in the trackers and the code hosts.
type Search struct {
	b        *twork.Board
	docs     *docs.Book
	repos    Repos
	sessions *session.Book
	wait     time.Duration
}

// NewSearch makes the search. wait is the longest wait for one service; 0 is 8 s.
func NewSearch(b *twork.Board, d *docs.Book, repos Repos, sessions *session.Book, wait time.Duration) *Search {
	return &Search{b: b, docs: d, repos: repos, sessions: sessions, wait: cmp.Or(wait, 8*time.Second)}
}

// Actions gives the entries of the table.
func (s *Search) Actions() []action.Spec {
	return []action.Spec{{ID: "search.all", Title: "Search", Kind: action.Read, Command: "item search", Run: s.all,
		Help: "Searches items, pull requests, CI runs and agent sessions for the text. The results come grouped by source.",
		Args: []action.Arg{{Name: "query", Type: action.String, Help: "The text.", Required: true},
			{Name: "project", Type: action.String, Help: "The project identifier, for example OVERSIRE."},
			{Name: "limit", Type: action.Int, Help: "Results for each source, at most 25. Default 10."}}}}
}

type row = map[string]any

// remote is one remote search: all projects of a tracker account, or one owner of a code host.
type remote struct {
	group, name string
	fetch       func(context.Context) ([]row, error)
}

func (s *Search) all(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Query   string `json:"query"`
		Project string `json:"project"`
		Limit   *int   `json:"limit"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return action.Answer{}, action.NotAllowed("The query is empty.")
	}
	limit := min(25, twork.LimitOf(in.Limit, 10))
	projects, err := s.b.Projects()
	if in.Project != "" {
		var p twork.Snap
		p, err = s.b.Project(in.Project)
		projects = []twork.Snap{p}
	}
	if err != nil {
		return action.Answer{}, err
	}

	lower := strings.ToLower(query)
	hit := func(texts ...string) bool {
		return slices.ContainsFunc(texts, func(t string) bool { return strings.Contains(strings.ToLower(t), lower) })
	}
	groups := map[string][]row{"items": {}, "prs": {}, "runs": {}, "sessions": {}}
	add := func(group string, r row) {
		if len(groups[group]) < limit {
			groups[group] = append(groups[group], r)
		}
	}
	// The loaded hits come first.
	accounts, refs := []wire.AccountID{}, map[wire.AccountID][]wire.ProjectRef{}
	for _, p := range projects {
		ref := p.Summary.Ref
		if refs[ref.Account] == nil {
			accounts = append(accounts, ref.Account)
		}
		refs[ref.Account] = append(refs[ref.Account], ref)
		for _, i := range p.Items {
			if hit(i.Key, i.Title) {
				o, _ := p.Option(i.StatusOptionID)
				add("items", row{"key": i.Key, "title": i.Title, "status": o.Name})
			}
		}
	}
	owners, hosts := []string{}, map[string]provider.CodeHost{}
	for _, repo := range s.docs.TrackedRepos(s.b.Options().Settings.Now()) {
		owner, _, _ := strings.Cut(repo, "/")
		if h, ok := s.repos.Host(repo); ok && hosts[strings.ToLower(owner)] == nil {
			owners, hosts[strings.ToLower(owner)] = append(owners, owner), h
		}
		prs, _ := s.docs.Changes(repo)
		for _, p := range prs {
			if hit(p.Title, p.HeadRefName, "#"+strconv.Itoa(p.Number)) {
				add("prs", row{"repo": repo, "number": p.Number, "title": p.Title, "state": p.State, "url": p.URL})
			}
		}
		runs, _ := s.docs.Runs(repo)
		for _, r := range runs {
			if hit(r.DisplayTitle, r.HeadBranch, r.WorkflowName, r.Name) {
				add("runs", row{"repo": repo, "id": r.ID, "title": r.DisplayTitle, "branch": r.HeadBranch, "status": cmp.Or(r.Conclusion, r.Status)})
			}
		}
	}
	open := s.sessions.All()
	slices.SortStableFunc(open, func(x, y wire.DaemonSession) int { return strings.Compare(x.Key, y.Key) })
	for _, a := range open {
		if a.Key != "" && hit(a.Key, a.Prompt, a.LastMessage, a.Repo) {
			add("sessions", row{"key": a.Key, "agent": a.Harness, "phase": a.State, "repo": a.Repo})
		}
	}

	var sources []remote
	for _, account := range accounts {
		t, err := s.b.Tracker(ctx, account)
		if err != nil {
			sources = append(sources, remote{"items", account.Provider + "/" + account.ID, func(context.Context) ([]row, error) { return nil, err }})
			continue
		}
		if searcher, ok := t.(provider.ItemSearcher); ok {
			sources = append(sources, remote{"items", account.Provider + "/" + account.ID, func(ctx context.Context) ([]row, error) {
				items, err := searcher.SearchItems(ctx, query, refs[account], limit)
				var out []row
				for _, i := range items {
					out = append(out, row{"key": i.Key, "title": i.Title})
				}
				return out, err
			}})
		}
	}
	for _, owner := range owners {
		h := hosts[strings.ToLower(owner)]
		if searcher, ok := h.(provider.ChangeSearcher); ok {
			sources = append(sources, remote{"prs", h.Account().Provider + "/" + owner, func(ctx context.Context) ([]row, error) {
				prs, err := searcher.SearchChanges(ctx, query, limit)
				var out []row
				for _, p := range prs {
					out = append(out, row{"number": p.Number, "title": p.Title, "state": p.State, "url": p.URL})
				}
				return out, err
			}})
		}
	}
	found, slow := s.gather(ctx, sources)
	// A loaded item joins by its key, a pull request by its URL.
	same := map[string]string{"items": "key", "prs": "url"}
	for n, src := range sources {
		field := same[src.group]
		for _, r := range found[n] {
			if !slices.ContainsFunc(groups[src.group], func(have row) bool { return have[field] == r[field] }) {
				add(src.group, r)
			}
		}
	}

	n, data := 0, map[string]any{}
	for name, list := range groups {
		n, data[name] = n+len(list), list
	}
	summary := fmt.Sprintf("%d results for %q.", n, query)
	if n == 1 {
		summary = fmt.Sprintf("1 result for %q.", query)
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
			summary += fmt.Sprintf(" No answer in %d s from: %s.", int(s.wait.Seconds()), list)
		}
		if list := named("error"); list != "" {
			summary += fmt.Sprintf(" Failed: %s.", list)
		}
	}
	return action.Answer{Summary: summary, Data: data}, nil
}

// gather runs the sources at the same time. The rows come in source order. A source that fails or is not done
// in time gives no rows and is named in slow.
func (s *Search) gather(ctx context.Context, sources []remote) ([][]row, []row) {
	ctx, cancel := context.WithTimeout(provider.WithUser(ctx), s.wait)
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
