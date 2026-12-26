package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

const (
	sha      = "6dcb09b5b57875f334f61aebed695e2e4193db5e"
	openPath = "repos/acme/app/pulls?state=open&per_page=100"
	pollPath = "repos/acme/app/pulls?state=all&sort=updated&direction=desc&per_page=30"
)

func acme(repos string) vendors.Account {
	return vendors.Account{ID: vendors.AccountID{Provider: "github", ID: "trial"}, Values: map[string]string{"owner": "acme", "repos": repos}}
}

// replayHost plays the files of dir, with no kept answers.
func replayHost(t *testing.T, dir string) (*CodeHost, *adaptertest.Replay) {
	r := newRig(t)
	replay := adaptertest.NewReplay(dir, nil, nil)
	r.env.CacheDir, r.env.Runner = "", replay
	return New(acme("acme/app"), r.env), replay
}

func TestConformance(t *testing.T) {
	var replays []*adaptertest.Replay
	mk := func(s adaptertest.Scenario) (vendors.Adapter, error) {
		dir := "testdata"
		if s == adaptertest.Unauthorized {
			dir = "testdata/unauthorized"
		}
		h, replay := replayHost(t, dir)
		replays = append(replays, replay)
		return h, nil
	}
	if err := adaptertest.Provider(t.Context(), mk); err != nil {
		t.Error(err)
	}
	h, _ := mk(adaptertest.Normal)
	if got := h.Flags(); !slices.Equal(got, []vendors.Capability{code.CapChangeActions}) {
		t.Error("flags", got) // a flag has no interface
	}
	o := adaptertest.CodeHostOptions{SHA: sha}
	if err := adaptertest.CodeHost(t.Context(), h.(code.CodeHost), o); err != nil {
		t.Error(err)
	}
	for _, r := range replays {
		if missing := r.Missing(); len(missing) > 0 {
			t.Error(missing)
		}
	}
}

// TestReplayFiles reads the files that the app tests use.
func TestReplayFiles(t *testing.T) {
	h, replay := replayHost(t, "testdata")
	for name, check := range map[string]func(t *testing.T){
		"search": func(t *testing.T) {
			list, err := h.SearchChanges(t.Context(), "  fix   login ", 5)
			if err != nil || len(list) != 2 {
				t.Fatal(list, err)
			}
			first, second := list[0], list[1]
			if first.Number != 12 || first.State != "OPEN" || first.Author.Login != "ada" ||
				first.URL != "https://github.com/acme/app/pull/12" ||
				!slices.Equal(first.Labels, []code.ChangeLabel{{Name: "bug", Color: "d73a4a"}}) {
				t.Fatal(first)
			}
			if second.Number != 9 || second.State != "MERGED" || second.IsDraft || second.HeadRefName != "" {
				t.Fatal(second)
			}
		},
		"collaborators with no bot": func(t *testing.T) {
			people, err := h.Collaborators(t.Context(), h.RepoRef("acme/app"))
			want := []vendors.PersonRef{{ID: "7671010", Name: "ada", Login: "ada"}, {ID: "1001", Name: "bo", Login: "bo"}}
			if err != nil || !slices.Equal(people, want) {
				t.Fatal(people, err)
			}
		},
		"files": func(t *testing.T) {
			files, err := h.ChangeFiles(t.Context(), code.ChangeRef{Repo: h.RepoRef("oversire/oversire"), Number: 13})
			if err != nil || len(files) != 3 {
				t.Fatal(files, err)
			}
			added, removed := 0, 0
			for _, f := range files {
				added, removed = added+f.Added, removed+f.Removed
				if f.Patch == nil || f.Binary {
					t.Error(f.Path)
				}
			}
			if added != 11 || removed != 2 {
				t.Fatal(added, removed)
			}
		},
	} {
		t.Run(name, check)
	}
	if missing := replay.Missing(); len(missing) > 0 {
		t.Fatal(missing)
	}
}

// openRow is a row of the open list. age is the time since its creation at t0.
func openRow(n int, author string, age time.Duration, more ...string) string {
	return fmt.Sprintf(`{"number":%d,"title":"t","state":"open","user":{"login":%q},"created_at":%q%s}`,
		n, author, t0.Add(-age).Format(time.RFC3339), strings.Join(append([]string{""}, more...), ","))
}

// found is the answer of the search: the numbers of the review requests and of the own ones.
func found(login string, review, mine []int) adaptertest.Answer {
	nodes := func(numbers []int) string {
		out := []string{}
		for _, n := range numbers {
			out = append(out, fmt.Sprintf(`{"number":%d,"title":"t","state":"OPEN"}`, n))
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	return reply(200, fmt.Sprintf(`{"data":{"viewer":{"login":%q},"review":{"nodes":%s},"mine":{"nodes":%s}}}`,
		login, nodes(review), nodes(mine)), "")
}

// numbers gives "5 9*": the star marks an own one.
func numbers(list []code.ChangeRequest) string {
	var out []string
	for _, c := range list {
		s := strconv.Itoa(c.Number)
		if c.Mine {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

type searchVars struct {
	Review, Mine         string
	N                    int
	WithReview, WithMine bool
}

// searches gives the variables of each search call. No call must ask for the user.
func searches(t *testing.T, r *rig) []searchVars {
	var out []searchVars
	for _, req := range r.sent() {
		if req.URL.String() == "user" {
			t.Fatal("a call to user")
		}
		if req.URL.String() != "graphql" {
			continue
		}
		data, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		req.Body = io.NopCloser(strings.NewReader(string(data)))
		var p struct{ Variables searchVars }
		if err := json.Unmarshal(data, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.Variables)
	}
	return out
}

func TestChanges(t *testing.T) {
	both := code.ChangeFilter{Mine: true, ReviewRequested: true}
	drafts := code.ChangeFilter{Mine: true, ReviewRequested: true, IncludeDrafts: true}
	old, young := time.Hour, time.Minute
	type step struct {
		list     string // the body of the open list; "": a 304
		status   int    // of the open list, when it is not 200 or 304
		filter   code.ChangeFilter
		search   adaptertest.Answer // zero: found("ada", 5, 9)
		later    time.Duration
		user     bool
		fresh    bool // a new instance on the same folder
		want     string
		searched bool
		fails    error
	}
	ab, later := found("ada", []int{5}, []int{9}), found("ada", []int{5}, []int{9, 3})
	unfound := "[" + openRow(3, "bob", old, `"requested_reviewers":[{"login":"ada"}]`) + "," + openRow(4, "ada", old) + "]"
	first := step{list: "[]", filter: both, want: "5 9*", searched: true}
	again := func(want string, searched bool) step { // a 304
		return step{filter: both, want: want, searched: searched}
	}
	row := func(author string, age time.Duration, more ...string) string {
		return "[" + openRow(3, author, age, more...) + "]"
	}
	for name, steps := range map[string][]step{
		"the first call of a second instance is complete": {
			{list: row("ada", old), filter: both, want: "5 9* 3*", searched: true},
			{filter: both, fresh: true, want: "5 9* 3*", searched: true},
		},
		"review requests first, then own ones": {{list: "[]", search: found("ada", []int{5, 7}, []int{7, 9}), filter: both,
			want: "5 7 9*", searched: true}},
		"a 304 keeps":        {first, again("5 9*", false)},
		"a new filter":       {first, {filter: drafts, want: "5 9*", searched: true}},
		"10 minutes":         {first, {later: 10 * time.Minute, filter: both, want: "5 9*", searched: true}},
		"a call of a person": {first, {user: true, filter: both, want: "5 9*", searched: true}},
		"a young own one, then the search has it": {{list: row("ada", young), filter: both, want: "5 9* 3*", searched: true},
			{search: later, filter: both, want: "5 9* 3*", searched: true}, again("5 9* 3*", false)},
		"only own ones": {{list: unfound, search: found("ada", nil, []int{9}), filter: code.ChangeFilter{Mine: true},
			want: "9* 4*", searched: true}},
		"only review requests": {{list: unfound, search: found("ada", []int{5}, nil), filter: code.ChangeFilter{ReviewRequested: true},
			want: "5 3", searched: true}},
		"a young one of bob": {{list: row("bob", young), filter: both, want: "5 9*", searched: true}, again("5 9*", false)},
		"an old missing one": {{list: row("ada", old), filter: both, want: "5 9* 3*", searched: true}, again("5 9* 3*", false)},
		"a requested one": {{list: row("bob", old, `"requested_reviewers":[{"login":"ada"}]`), filter: both,
			want: "5 9* 3", searched: true}},
		"a young one and no login": {{list: row("ada", young), search: found("", []int{5}, nil), filter: both,
			want: "5", searched: true}, again("5 9* 3*", true)},
		"a draft, and a 304 with a new filter": {
			{list: row("ada", old, `"draft":true`), filter: both, want: "5 9*", searched: true},
			{filter: drafts, want: "5 9* 3*", searched: true},
		},
		"the limit": {{list: row("ada", old), filter: code.ChangeFilter{Mine: true, ReviewRequested: true, Limit: 2},
			want: "5 9*", searched: true}},
		"no kind": {{list: row("ada", old), want: ""}},
		"an error of the list": {
			{status: 500, filter: both, want: "5 9*", searched: true},
			{list: "[]", filter: both, want: "5 9*", searched: true},
		},
		"a block": {{status: 429, filter: both, fails: vendors.ErrRateLimited}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			h := New(acme("acme/app"), r.env)
			for i, s := range steps {
				r.advance(s.later)
				if s.fresh {
					h = New(acme("acme/app"), r.env)
				}
				switch {
				case s.status != 0:
					r.answers.On("GET", openPath, reply(s.status, "{}", ""))
				case s.list == "":
					r.answers.On("GET", openPath, reply(304, "", ""))
				default:
					r.answers.On("GET", openPath, reply(200, s.list, strconv.Quote(strconv.Itoa(i))))
				}
				if s.search.Body == "" {
					s.search = ab
				}
				r.answers.On("POST", "graphql", s.search)
				ctx := t.Context()
				if s.user {
					ctx = vendors.WithUser(ctx)
				}
				before := len(searches(t, r))
				list, err := h.Changes(ctx, h.RepoRef("acme/app"), s.filter)
				if !errors.Is(err, s.fails) {
					t.Fatal(i, err)
				}
				after := len(searches(t, r)) - before
				if got := numbers(list); got != s.want || after > 1 || (after == 1) != s.searched {
					t.Fatalf("step %d: %q, %d searches", i, got, after)
				}
			}
		})
	}

	t.Run("the variables of the search", func(t *testing.T) {
		r := newRig(t)
		h := New(acme("acme/app"), r.env)
		r.answers.On("GET", openPath, reply(200, "[]", `"1"`))
		r.answers.On("POST", "graphql", ab)
		for _, f := range []code.ChangeFilter{{Mine: true}, {ReviewRequested: true, IncludeDrafts: true, Limit: 500}} {
			if _, err := h.Changes(t.Context(), h.RepoRef("acme/app"), f); err != nil {
				t.Fatal(err)
			}
		}
		want := []searchVars{
			{Review: "repo:acme/app is:pr is:open review-requested:@me draft:false",
				Mine: "repo:acme/app is:pr is:open author:@me draft:false", N: 50, WithMine: true},
			{Review: "repo:acme/app is:pr is:open review-requested:@me",
				Mine: "repo:acme/app is:pr is:open author:@me", N: 100, WithReview: true},
		}
		if got := searches(t, r); !slices.Equal(got, want) {
			t.Fatal(got)
		}
	})
}

func TestChangeMapping(t *testing.T) {
	r := newRig(t)
	rest := `{"number":1,"title":"a","state":"closed","merged_at":"2026-09-02T00:00:00Z","merge_commit_sha":"m1",` +
		`"user":{"login":"ada"},"head":{"ref":"h","sha":"s1"},"base":{"ref":"main"},"html_url":"u","created_at":"c","updated_at":"d","body":null},` +
		`{"number":2,"title":"b","state":"closed","merge_commit_sha":"m2","user":null,"draft":true},` +
		`{"number":3,"title":"c","state":"open","merge_commit_sha":"m3","user":{"login":"bo"},"body":"text"},{}`
	r.answers.On("GET", "repos/acme/app/pulls?state=all&per_page=20&head=acme%3Ab", reply(200, "["+rest+"]", ""))
	r.answers.On("GET", openPath, reply(200, "[]", ""))
	r.answers.On("POST", "graphql", reply(200, `{"data":{"viewer":{"login":"ada"},"mine":{"nodes":[{},`+
		`{"number":4,"title":"d","state":"OPEN","author":null,"headRefName":"h","headRefOid":"s4","baseRefName":"main","url":"u",`+
		`"createdAt":"c","updatedAt":"d","reviewDecision":null,"additions":3,"deletions":1,"isDraft":false,`+
		`"labels":{"nodes":[{"name":"bug","color":"d73a4a"}]},"body":""}]}}}`, ""))
	h := New(acme("acme/app"), r.env)

	branch, err := h.ChangesOfBranch(t.Context(), h.RepoRef("acme/app"), "b")
	if err != nil {
		t.Fatal(err)
	}
	searched, err := h.Changes(t.Context(), h.RepoRef("acme/app"), code.ChangeFilter{Mine: true})
	if err != nil {
		t.Fatal(err)
	}
	r.env.Runner = run(func(context.Context, []string, []byte) ([]byte, []byte, error) {
		return []byte(`[{"number":5,"title":"e","state":"merged","author":{"login":""},"url":"u","labels":[]},{}]`), nil, nil
	})
	cli, err := New(acme(""), r.env).SearchChanges(t.Context(), "e", 5)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		`{"number":1,"title":"a","state":"MERGED","author":{"login":"ada"},"headRefName":"h","baseRefName":"main","url":"u","createdAt":"c","updatedAt":"d","additions":0,"deletions":0,"isDraft":false,"labels":[],"headSha":"s1","mergeSha":"m1"}`,
		`{"number":2,"title":"b","state":"CLOSED","author":{"login":"ghost"},"headRefName":"","baseRefName":"","url":"","createdAt":"","updatedAt":"","additions":0,"deletions":0,"isDraft":true,"labels":[]}`,
		`{"number":3,"title":"c","state":"OPEN","author":{"login":"bo"},"headRefName":"","baseRefName":"","url":"","createdAt":"","updatedAt":"","additions":0,"deletions":0,"isDraft":false,"labels":[],"body":"text"}`,
		`{"number":4,"title":"d","state":"OPEN","author":{"login":"ghost"},"headRefName":"h","baseRefName":"main","url":"u","createdAt":"c","updatedAt":"d","additions":3,"deletions":1,"isDraft":false,"labels":[{"name":"bug","color":"d73a4a"}],"headSha":"s4"}`,
		`{"number":5,"title":"e","state":"MERGED","author":{"login":"ghost"},"headRefName":"","baseRefName":"","url":"u","createdAt":"","updatedAt":"","additions":0,"deletions":0,"isDraft":false,"labels":[]}`,
	}
	var got []string
	for _, c := range slices.Concat(branch, searched, cli) {
		data, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, string(data))
	}
	if !slices.Equal(got, want) {
		t.Fatal(strings.Join(got, "\n"))
	}
}

func TestChecks(t *testing.T) {
	runs := []string{`{"name":"actions","status":"completed","app":{"slug":"github-actions"}}`}
	var statuses []string
	var want []checks.CICheck
	for i, row := range []struct {
		status, conclusion string
		state              checks.CICheckState
	}{
		{"completed", "success", checks.CICheckSuccess},
		{"completed", "failure", checks.CICheckFailure},
		{"completed", "timed_out", checks.CICheckFailure},
		{"completed", "action_required", checks.CICheckFailure},
		{"completed", "startup_failure", checks.CICheckFailure},
		{"completed", "cancelled", checks.CICheckCancelled},
		{"completed", "skipped", checks.CICheckSkipped},
		{"completed", "stale", checks.CICheckNeutral},
		{"in_progress", "", checks.CICheckRunning},
		{"queued", "", checks.CICheckPending},
	} {
		name := strconv.Itoa(i)
		runs = append(runs, fmt.Sprintf(`{"name":%q,"status":%q,"conclusion":%q,"app":{"slug":"x"},`+
			`"html_url":"h","started_at":"s","completed_at":"d"}`, name, row.status, row.conclusion))
		want = append(want, checks.CICheck{Name: name, App: "x", Kind: checks.CICheckRun, State: row.state, Conclusion: row.conclusion,
			URL: "h", StartedAt: "s", CompletedAt: "d"})
	}
	for _, row := range []struct {
		state string
		want  checks.CICheckState
	}{{"success", checks.CICheckSuccess}, {"failure", checks.CICheckFailure}, {"error", checks.CICheckFailure}, {"pending", checks.CICheckPending}} {
		statuses = append(statuses, fmt.Sprintf(`{"context":%q,"state":%q,"target_url":"","created_at":"c","updated_at":"u"}`, row.state, row.state))
		c := checks.CICheck{Name: row.state, Kind: checks.CICheckStatus, State: row.want, StartedAt: "c"}
		if row.want != checks.CICheckPending {
			c.Conclusion, c.CompletedAt = row.state, "u"
		}
		want = append(want, c)
	}
	r := newRig(t)
	r.answers.On("GET", "repos/acme/app/commits/s/check-runs?per_page=100", reply(200, `{"check_runs":[`+strings.Join(runs, ",")+`]}`, ""))
	r.answers.On("GET", "repos/acme/app/commits/s/status", reply(200, `{"statuses":[`+strings.Join(statuses, ",")+`]}`, ""))
	h := New(acme(""), r.env)
	got, err := h.Checks(t.Context(), h.RepoRef("acme/app"), "s")
	if err != nil || !slices.Equal(got, want) {
		t.Fatal(got, err)
	}
}

func TestSearchArgs(t *testing.T) {
	r := newRig(t)
	var calls [][]string
	r.env.Runner = run(func(_ context.Context, args []string, _ []byte) ([]byte, []byte, error) {
		calls = append(calls, args)
		return []byte("[]"), nil, nil
	})
	h := New(acme(""), r.env)
	for _, s := range []struct {
		query string
		limit int
	}{{" ", 5}, {"a", 0}, {"-label:x  fix", 500}} {
		if list, err := h.SearchChanges(t.Context(), s.query, s.limit); err != nil || list == nil || len(list) != 0 {
			t.Fatal(list, err)
		}
	}
	want := "search prs --owner acme --limit 100 --json number,title,state,author,url,createdAt,updatedAt,isDraft,labels,body -- -label:x fix"
	if len(calls) != 1 || !slices.Equal(calls[0], strings.Fields(want)) {
		t.Fatal(calls)
	}
}

func TestReads(t *testing.T) {
	repoPage := func(next bool, path string) adaptertest.Answer {
		return reply(200, fmt.Sprintf(`{"data":{"repositoryOwner":{"repositories":{"nodes":[{"nameWithOwner":%q,"isPrivate":true}],`+
			`"pageInfo":{"hasNextPage":%t,"endCursor":"c"}}}}}`, path, next), "")
	}
	for name, check := range map[string]func(t *testing.T, r *rig, h *CodeHost){
		"repos over two pages, sorted with no case": func(t *testing.T, r *rig, h *CodeHost) {
			r.answers.On("POST", "graphql", repoPage(true, "acme/b"), repoPage(false, "acme/C"))
			repos, err := h.Repos(t.Context())
			if err != nil || len(repos) != 2 || repos[0].Ref != h.RepoRef("acme/b") || !repos[0].Private || len(r.sent()) != 2 {
				t.Fatal(repos, err)
			}
			if got := sentBodies(t, r)[1]; !strings.Contains(got, `"after":"c"`) {
				t.Fatal(got)
			}
		},
		"no owner": func(t *testing.T, r *rig, h *CodeHost) {
			r.answers.On("POST", "graphql", reply(200, `{"data":{"repositoryOwner":null}}`, ""))
			if _, err := h.Repos(t.Context()); !errors.Is(err, vendors.ErrNotFound) {
				t.Fatal(err)
			}
		},
		"files over two pages": func(t *testing.T, r *rig, h *CodeHost) {
			page := strings.Repeat(`{"filename":"f","status":"modified","additions":1},`, 100)
			path := "repos/acme/app/pulls/7/files?per_page=100&page="
			r.answers.On("GET", path+"1", reply(200, "["+strings.TrimSuffix(page, ",")+"]", ""))
			r.answers.On("GET", path+"2", reply(200, `[{"filename":"gone","status":"removed","deletions":4,"patch":"p"},`+
				`{"filename":"new","previous_filename":"old","status":"renamed","patch":""},`+
				`{"filename":"copy","previous_filename":"orig","status":"copied","additions":1},`+
				`{"filename":"logo","status":"added"},{"filename":"mode","status":"changed","patch":""}]`, ""))
			files, err := h.ChangeFiles(t.Context(), code.ChangeRef{Repo: h.RepoRef("acme/app"), Number: 7})
			if err != nil || len(files) != 105 {
				t.Fatal(len(files), err)
			}
			var got []string
			for _, f := range files[100:] {
				got = append(got, fmt.Sprintf("%s %s %s %t %t", f.Path, f.Status, f.OldPath, f.Binary, f.Patch == nil))
			}
			want := []string{"gone D  false false", "new R old false false", "copy A  false true", "logo A  true true", "mode M  false false"}
			if !slices.Equal(got, want) {
				t.Fatal(got)
			}
		},
		"the branch is encoded": func(t *testing.T, r *rig, h *CodeHost) {
			r.answers.On("GET", "repos/acme/app/pulls?state=all&per_page=20&head=acme%3Aoversire-1%2Fx", reply(200, "[]", ""))
			if list, err := h.ChangesOfBranch(t.Context(), h.RepoRef("acme/app"), "oversire-1/x"); err != nil || list == nil {
				t.Fatal(list, err)
			}
		},
		"the files of a commit": func(t *testing.T, r *rig, h *CodeHost) {
			r.answers.On("GET", "repos/acme/app/commits/a", reply(200, `{"files":[{"filename":"a.go"},{"filename":"b/c.go"}]}`, ""))
			files, err := h.CommitFiles(t.Context(), h.RepoRef("acme/app"), "a")
			if err != nil || !slices.Equal(files, []string{"a.go", "b/c.go"}) {
				t.Fatal(files, err)
			}
		},
		"the commit message": func(t *testing.T, r *rig, h *CodeHost) {
			r.answers.On("GET", "repos/acme/app/commits/a", reply(200, `{"commit":{"message":"\n Fix \n\nWhy.\n"}}`, ""))
			r.answers.On("GET", "repos/acme/app/commits/b", reply(200, `{"commit":{}}`, ""))
			message, err := h.CommitMessage(t.Context(), h.RepoRef("acme/app"), "a")
			if err != nil || message != "Fix \n\nWhy." {
				t.Fatalf("%q %v", message, err)
			}
			if _, err := h.CommitMessage(t.Context(), h.RepoRef("acme/app"), "b"); !errors.Is(err, vendors.ErrDecoding) {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			check(t, r, New(acme(""), r.env))
		})
	}
}

func TestDeleteBranch(t *testing.T) {
	for _, tt := range []struct {
		name, path string
		status     int
		body       string
		fails      error
	}{
		{name: "x", path: "x", status: 204},
		{name: "x", path: "x", status: 404, body: `{"message":"Not Found"}`},
		{name: "x", path: "x", status: 422, body: `{"message":"Reference does not exist"}`},
		{name: "x", path: "x", status: 403, body: `{"message":"Resource not accessible"}`, fails: vendors.ErrForbidden},
		{name: "a/b#1?", path: "a/b%231%3F", status: 204},
	} {
		r := newRig(t)
		r.answers.On("DELETE", "repos/acme/app/git/refs/heads/"+tt.path, reply(tt.status, tt.body, ""))
		h := New(acme(""), r.env)
		if err := h.DeleteBranch(t.Context(), h.RepoRef("acme/app"), tt.name); !errors.Is(err, tt.fails) {
			t.Error(tt.name, tt.status, err)
		}
	}
}

func TestPoll(t *testing.T) {
	row := func(n int, state, merged string, created, updated int) string {
		at := func(min int) string { return t0.Add(time.Duration(min) * time.Minute).Format(time.RFC3339) }
		return fmt.Sprintf(`{"number":%d,"title":"t%d","state":%q,"user":{"login":"ada"},"html_url":"u","created_at":%q,`+
			`"updated_at":%q,"merged_at":%q}`, n, n, state, at(created), at(updated), merged)
	}
	r := newRig(t)
	h := New(acme("acme/app"), r.env)
	cursor := vendors.Cursor("")
	poll := func(answer adaptertest.Answer) []string {
		r.answers.On("GET", pollPath, answer)
		page, err := h.Poll(t.Context(), cursor)
		if err != nil || page.Budget == nil || page.Busy {
			t.Fatal(page, err)
		}
		cursor = page.Cursor
		var ids []string
		for _, e := range page.Events {
			if e.Schema != 1 || e.Provider != "github" || e.Account != h.Account() || e.Kind != "change" {
				t.Fatal(e)
			}
			var ref code.ChangeRef
			err := json.Unmarshal(e.Subject.Ref, &ref)
			if err != nil || e.Subject.Kind != "change" || ref.Repo != h.RepoRef("acme/app") || ref.URL != "u" ||
				!strings.Contains(e.ID, fmt.Sprintf("#%d-", ref.Number)) {
				t.Fatal(e.ID, string(e.Subject.Ref))
			}
			ids = append(ids, e.ID+" "+e.Summary.Title+" "+e.Summary.Status+" "+e.Summary.Actor)
		}
		return ids
	}
	before := "[" + row(1, "open", "", 0, 1) + "]"
	after := "[" + row(3, "open", "", 3, 3) + "," + row(1, "closed", "2026-10-01T10:02:00Z", 0, 2) + "," +
		row(4, "closed", "", 0, 4) + "," + row(5, "open", "", 0, 5) + "]"
	if ids := poll(reply(200, before, `"1"`)); ids != nil {
		t.Fatal(ids)
	}
	if ids := poll(reply(304, "", "")); ids != nil {
		t.Fatal(ids)
	}
	id := func(n int, action string, min int, status string) string {
		return fmt.Sprintf("github-acme/app#%d-%s-%d t%d %s ada", n, action, t0.Unix()+int64(min)*60, n, status)
	}
	want := []string{id(1, "merged", 2, "closed"), id(3, "opened", 3, "open"), id(4, "closed", 4, "closed"), id(5, "updated", 5, "open")}
	if ids := poll(reply(200, after, `"2"`)); !slices.Equal(ids, want) {
		t.Fatal(ids)
	}
	if ids := poll(reply(200, after, `"3"`)); ids != nil {
		t.Fatal(ids)
	}
	for _, req := range r.sent() {
		if req.Method != http.MethodGet || req.URL.String() != pollPath {
			t.Fatal(req.URL)
		}
	}
	for _, repos := range []string{"", "acme/app,acme/web"} {
		if _, err := New(acme(repos), r.env).Poll(t.Context(), ""); vendors.Code(err) != "repos" {
			t.Error(repos, err)
		}
	}
}

// sentBodies gives "METHOD path body" for each call.
func sentBodies(t *testing.T, r *rig) []string {
	var out []string
	for _, req := range r.sent() {
		line := req.Method + " " + req.URL.String()
		if req.Body != nil {
			data, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			line += " " + string(data)
		}
		out = append(out, line)
	}
	return out
}

func TestPerform(t *testing.T) {
	const pull = "repos/acme/app/pulls/7"
	for name, tt := range map[string]struct {
		action code.ChangeAction
		want   string // "": no call
	}{
		"approve": {code.ChangeAction{Type: code.ChangeApprove}, `POST ` + pull + `/reviews {"event":"APPROVE"}`},
		"approve with a body": {code.ChangeAction{Type: code.ChangeApprove, Body: "ok"},
			`POST ` + pull + `/reviews {"body":"ok","event":"APPROVE"}`},
		"request changes": {code.ChangeAction{Type: code.ChangeRequestChanges, Body: "no"},
			`POST ` + pull + `/reviews {"body":"no","event":"REQUEST_CHANGES"}`},
		"comment": {code.ChangeAction{Type: code.ChangeComment, Body: "hi"},
			`POST repos/acme/app/issues/7/comments {"body":"hi"}`},
		"merge": {code.ChangeAction{Type: code.ChangeMerge, Method: settings.MethodSquash},
			`PUT ` + pull + `/merge {"merge_method":"squash"}`},
		"merge of one head": {code.ChangeAction{Type: code.ChangeMerge, Method: settings.MethodSquash, HeadSHA: "9fceb02"},
			`PUT ` + pull + `/merge {"merge_method":"squash","sha":"9fceb02"}`},
		"close":                   {code.ChangeAction{Type: code.ChangeClose}, `PATCH ` + pull + ` {"state":"closed"}`},
		"an unknown action":       {code.ChangeAction{Type: "reopen"}, ""},
		"a merge with no method":  {code.ChangeAction{Type: code.ChangeMerge}, ""},
		"a merge with an unknown": {code.ChangeAction{Type: code.ChangeMerge, Method: "fast"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			method, rest, _ := strings.Cut(tt.want, " ")
			path, _, _ := strings.Cut(rest, " ")
			r.answers.On(method, path, reply(200, "{}", ""))
			h := New(acme(""), r.env)
			err := h.Perform(t.Context(), code.ChangeRef{Repo: h.RepoRef("acme/app"), Number: 7}, tt.action)
			if tt.want == "" {
				if !errors.Is(err, vendors.ErrVendor) || len(r.sent()) != 0 {
					t.Fatal(err, sentBodies(t, r))
				}
				return
			}
			if got := sentBodies(t, r); err != nil || !slices.Equal(got, []string{tt.want}) {
				t.Fatal(got, err)
			}
		})
	}
}

// pullAnswer is the answer of a write of pull request 7.
func pullAnswer(draft bool) string {
	return fmt.Sprintf(`{"number":7,"state":"open","draft":%t,"node_id":"PR_7"}`, draft)
}

func TestOpenChange(t *testing.T) {
	const (
		text  = "Secret text of the body"
		post  = "POST repos/acme/app/pulls"
		heads = "GET repos/acme/app/pulls?state=all&per_page=20&head=acme%3Aoversire-1%2Fx"
		exist = `{"message":"Validation Failed","errors":[{"resource":"PullRequest","code":"custom",` +
			`"message":"A pull request already exists for acme:oversire-1/x."}]}`
	)
	sent := func(base string) string {
		return post + ` {"base":"` + base + `","body":"` + text + `","draft":false,"head":"oversire-1/x","title":"T"}`
	}
	for name, tt := range map[string]struct {
		base, open, list string // list: the pull requests of the head
		status           int
		want             []string
		fails            error
	}{
		"with a base":             {base: "dev", status: 201, open: pullAnswer(false), want: []string{sent("dev")}},
		"with the default branch": {status: 201, open: pullAnswer(false), want: []string{"GET repos/acme/app", sent("trunk")}},
		"an open one": {base: "dev", status: 422, open: exist,
			list: `[{"number":3,"state":"closed"},{"number":7,"state":"open"}]`,
			want: []string{sent("dev"), heads, `PATCH repos/acme/app/pulls/7 {"base":"dev","body":"` + text + `","title":"T"}`}},
		"no open one": {base: "dev", status: 422, open: exist, list: `[{"number":3,"state":"closed"}]`,
			want: []string{sent("dev"), heads}, fails: vendors.ErrVendor},
		"a different 422": {base: "dev", status: 422, open: `{"message":"Validation Failed"}`,
			want: []string{sent("dev")}, fails: vendors.ErrVendor},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			fake := r.env.Runner
			r.env.Runner = run(func(ctx context.Context, args []string, stdin []byte) ([]byte, []byte, error) {
				if strings.Contains(strings.Join(args, " "), text) {
					t.Error("the body is in the arguments")
				}
				return fake.Run(ctx, "gh", args, stdin)
			})
			r.answers.On("GET", "repos/acme/app", reply(200, `{"default_branch":"trunk"}`, ""))
			r.answers.On("POST", "repos/acme/app/pulls", reply(tt.status, tt.open, ""))
			r.answers.On("GET", strings.TrimPrefix(heads, "GET "), reply(200, tt.list, ""))
			r.answers.On("PATCH", "repos/acme/app/pulls/7", reply(200, pullAnswer(false), ""))
			h := New(acme(""), r.env)
			c, err := h.OpenChange(t.Context(), h.RepoRef("acme/app"),
				code.ChangeDraft{Head: "oversire-1/x", Base: tt.base, Title: "T", Body: text})
			if !errors.Is(err, tt.fails) || err == nil && c.Number != 7 {
				t.Fatal(c, err)
			}
			if got := sentBodies(t, r); !slices.Equal(got, tt.want) {
				t.Fatal(got)
			}
		})
	}
}

func TestUpdateChange(t *testing.T) {
	const patch = "PATCH repos/acme/app/pulls/7 "
	for name, tt := range map[string]struct {
		base  string
		draft bool
		want  []string
	}{
		"ready":   {base: "dev", want: []string{patch + `{"base":"dev","body":"B","title":"T"}`}},
		"no base": {want: []string{patch + `{"body":"B","title":"T"}`}},
		"a draft": {draft: true, want: []string{patch + `{"body":"B","title":"T"}`,
			`POST graphql {"query":` + strconv.Quote(readyMutation) + `,"variables":{"id":"PR_7"}}`}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.answers.On("PATCH", "repos/acme/app/pulls/7", reply(200, pullAnswer(tt.draft), ""))
			r.answers.On("POST", "graphql", reply(200, `{"data":{"markPullRequestReadyForReview":{}}}`, ""))
			h := New(acme(""), r.env)
			c, err := h.UpdateChange(t.Context(), h.RepoRef("acme/app"), 7,
				code.ChangeDraft{Base: tt.base, Title: "T", Body: "B"})
			if err != nil || c.Number != 7 || c.IsDraft {
				t.Fatal(c, err)
			}
			if got := sentBodies(t, r); !slices.Equal(got, tt.want) {
				t.Fatal(got)
			}
		})
	}
}

func TestDescriptor(t *testing.T) {
	d := Descriptor(newRig(t).env)
	if slices.ContainsFunc(d.Fields, func(f vendors.Field) bool { return f.Kind == vendors.FieldSecret }) {
		t.Fatal("a secret field")
	}
	for owner, want := range map[string]string{"acme": "acme", "": "home"} {
		a := vendors.Account{ID: vendors.AccountID{Provider: "github", ID: "home"},
			Values: map[string]string{"owner": owner, "repos": "acme/app, acme/web"}}
		p, err := d.Make(a)
		if err != nil || p.Account() != (vendors.AccountID{Provider: "github", ID: want}) {
			t.Fatal(p, err)
		}
		a.ID.ID = want
		if _, err := vendors.NewRegistry(d).Make(a); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLiveCodeHost reads a repository with the gh login of this machine. It writes nothing.
func TestLiveCodeHost(t *testing.T) {
	if os.Getenv("OVERSIRE_LIVE") != "1" {
		t.Skip("set OVERSIRE_LIVE=1")
	}
	h := New(vendors.Account{Values: map[string]string{"owner": "oversire", "repos": "oversire/cli"}}, Env{
		Runner: proc.Local{}, Gates: vendors.NewGates(vendors.GatesOptions{}), CacheDir: t.TempDir(), Now: time.Now,
		Log: slog.New(slog.DiscardHandler),
	})
	ctx := t.Context()
	me, err := h.Probe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	repos, err := h.Repos(ctx)
	if err != nil || len(repos) == 0 {
		t.Fatal(len(repos), err)
	}
	changes, err := h.Changes(ctx, h.RepoRef("oversire/cli"), code.ChangeFilter{Mine: true, ReviewRequested: true, IncludeDrafts: true})
	if err != nil {
		t.Fatal(err)
	}
	first, err := h.Poll(ctx, "")
	if err != nil || !first.Baseline {
		t.Fatal(first.Baseline, err)
	}
	next, err := h.Poll(ctx, first.Cursor)
	if err != nil || next.Baseline {
		t.Fatal(next.Baseline, err)
	}
	t.Log(me.Person.Login != "", len(repos), "repos,", len(changes), "changes,", len(next.Events), "events")
}

// argvRunner keeps the args of each gh run.
type argvRunner struct {
	Runner
	args *[]string
}

func (a argvRunner) Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error) {
	*a.args = append(*a.args, args...)
	return a.Runner.Run(ctx, exe, args, stdin)
}

func TestRepoWebhooks(t *testing.T) {
	const hooks = "repos/acme/app/hooks"
	saved := `{"id":7,"active":true,"config":{"url":"https://hub.example/hook"},"last_response":{"code":null}}`
	spec := vendors.RepoWebhookSpec{URL: "https://hub.example/hook", Secret: "s3cret-of-the-hook", Events: []string{"pull_request"}}
	body := `{"active":true,"config":{"content_type":"json","insecure_ssl":"0","secret":"s3cret-of-the-hook","url":"https://hub.example/hook"},"events":["pull_request"],"name":"web"}`
	hook := vendors.RepoWebhook{ID: "7", URL: spec.URL, Active: true}
	for _, tc := range []struct {
		name    string
		answers map[string]adaptertest.Answer
		run     func(context.Context, *CodeHost) (any, error)
		want    any
		err     error
		sent    []string // method, path and body
	}{
		{name: "list", answers: map[string]adaptertest.Answer{
			"GET " + hooks + "?per_page=100": reply(200, `[{"id":7,"active":false,"config":{"url":"https://hub.example/webhook"},"last_response":{"code":401}}]`, "")},
			run:  func(ctx context.Context, h *CodeHost) (any, error) { return h.RepoWebhooks(ctx, "acme/app") },
			want: []vendors.RepoWebhook{{ID: "7", URL: "https://hub.example/webhook", LastStatus: 401}},
			sent: []string{"GET " + hooks + "?per_page=100 "}},
		{name: "make", answers: map[string]adaptertest.Answer{"POST " + hooks: reply(201, saved, ""), "POST " + hooks + "/7/pings": reply(204, "", "")},
			run: func(ctx context.Context, h *CodeHost) (any, error) {
				return h.SaveRepoWebhook(ctx, "acme/app", "", spec)
			},
			want: hook, sent: []string{"POST " + hooks + " " + body, "POST " + hooks + "/7/pings "}},
		{name: "change, the ping fails", answers: map[string]adaptertest.Answer{"PATCH " + hooks + "/7": reply(200, saved, "")},
			run: func(ctx context.Context, h *CodeHost) (any, error) {
				return h.SaveRepoWebhook(ctx, "acme/app", "7", spec)
			},
			want: hook, sent: []string{"PATCH " + hooks + "/7 " + body, "POST " + hooks + "/7/pings "}},
		{name: "delete", answers: map[string]adaptertest.Answer{"DELETE " + hooks + "/7": reply(204, "", "")},
			run: func(ctx context.Context, h *CodeHost) (any, error) {
				return nil, h.DeleteRepoWebhook(ctx, "acme/app", "7")
			},
			sent: []string{"DELETE " + hooks + "/7 "}},
		{name: "delete a hook that is gone", answers: map[string]adaptertest.Answer{"DELETE " + hooks + "/7": reply(404, `{}`, "")},
			run: func(ctx context.Context, h *CodeHost) (any, error) {
				return nil, h.DeleteRepoWebhook(ctx, "acme/app", "7")
			},
			sent: []string{"DELETE " + hooks + "/7 "}},
		{name: "no admin", answers: map[string]adaptertest.Answer{"POST " + hooks: reply(403, `{"message":"Must have admin rights."}`, "")},
			run: func(ctx context.Context, h *CodeHost) (any, error) {
				return h.SaveRepoWebhook(ctx, "acme/app", "", spec)
			},
			want: vendors.RepoWebhook{}, err: vendors.ErrForbidden, sent: []string{"POST " + hooks + " " + body}},
		{name: "no repo", answers: map[string]adaptertest.Answer{"GET " + hooks + "?per_page=100": reply(404, `{}`, "")},
			run:  func(ctx context.Context, h *CodeHost) (any, error) { return h.RepoWebhooks(ctx, "acme/app") },
			want: []vendors.RepoWebhook(nil), err: vendors.ErrNotFound, sent: []string{"GET " + hooks + "?per_page=100 "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			for key, answer := range tc.answers {
				method, path, _ := strings.Cut(key, " ")
				r.answers.On(method, path, answer)
			}
			var args []string
			r.env.Runner = argvRunner{r.env.Runner, &args}
			got, err := tc.run(t.Context(), New(acme("acme/app"), r.env))
			if !errors.Is(err, tc.err) || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", tc.want) {
				t.Errorf("got %#v, %v", got, err)
			}
			var sent []string
			for _, req := range r.sent() {
				var body []byte
				if req.Body != nil {
					body, _ = io.ReadAll(req.Body)
				}
				sent = append(sent, req.Method+" "+req.URL.String()+" "+string(body))
			}
			if !slices.Equal(sent, tc.sent) {
				t.Errorf("sent %q", sent)
			}
			if strings.Contains(strings.Join(args, " "), spec.Secret) {
				t.Error("the secret is in argv")
			}
		})
	}
}
