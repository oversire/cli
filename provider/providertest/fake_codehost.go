package providertest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// FakeCodeHost is an in-memory code host with one repo "fake/app" and one open change. It keeps webhooks for each repo.
type FakeCodeHost struct {
	fake
	changes []provider.ChangeRequest

	Hooks    map[string][]provider.RepoWebhook // by repo
	Secrets  map[string]string                 // the last secret of each repo
	NoAdmin  map[string]bool                   // the webhooks of these repos are refused
	lastHook int
}

func NewFakeCodeHost() *FakeCodeHost {
	h := &FakeCodeHost{fake: fake{
		account: wire.AccountID{Provider: "fake-code", ID: "fake"},
		Caps:    []provider.Capability{provider.CapChangeActions},
	}, Hooks: map[string][]provider.RepoWebhook{}, Secrets: map[string]string{}, NoAdmin: map[string]bool{}}
	h.open(h.RepoRef("fake/app"), provider.ChangeDraft{Head: "FAKE-1", Title: "Add the fake"})
	return h
}

func (h *FakeCodeHost) RepoRef(path string) wire.RepoRef {
	return wire.RepoRef{Account: h.account, Path: path, URL: "https://code.fake/" + path}
}

// open adds a change. The caller holds mu, or is the constructor.
func (h *FakeCodeHost) open(r wire.RepoRef, d provider.ChangeDraft) provider.ChangeRequest {
	n := len(h.changes) + 1
	at := h.tick().Format(time.RFC3339)
	c := provider.ChangeRequest{
		Number: n, Title: d.Title, State: "OPEN", Author: provider.ChangeAuthor{Login: fakePerson.Login}, HeadRefName: d.Head,
		BaseRefName: d.Base, URL: r.URL + "/pull/" + strconv.Itoa(n), CreatedAt: at, UpdatedAt: at, Additions: 3, Deletions: 1,
		Labels: []provider.ChangeLabel{}, Body: d.Body, HeadSHA: "abc1234", Mine: true,
	}
	if c.BaseRefName == "" {
		c.BaseRefName = "main"
	}
	h.changes = append(h.changes, c)
	return c
}

// matches gives the changes that keep wants, newest first.
func (h *FakeCodeHost) matches(keep func(provider.ChangeRequest) bool) []provider.ChangeRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []provider.ChangeRequest
	for _, c := range slices.Backward(h.changes) {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

// change gives the stored change. The caller holds mu.
func (h *FakeCodeHost) change(number int) (*provider.ChangeRequest, error) {
	if number < 1 || number > len(h.changes) {
		return nil, notFound()
	}
	return &h.changes[number-1], nil
}

func (h *FakeCodeHost) Repos(context.Context) ([]provider.Repo, error) {
	return []provider.Repo{{Ref: h.RepoRef("fake/app")}}, nil
}

func (h *FakeCodeHost) Owners(context.Context) (string, []string, error) {
	return "fake", []string{"fake-org"}, h.Err
}

func (h *FakeCodeHost) Changes(_ context.Context, _ wire.RepoRef, f provider.ChangeFilter) ([]provider.ChangeRequest, error) {
	out := h.matches(func(c provider.ChangeRequest) bool { return c.State == "OPEN" && (f.IncludeDrafts || !c.IsDraft) })
	if f.Limit > 0 {
		out = out[:min(len(out), f.Limit)]
	}
	return out, nil
}

func (h *FakeCodeHost) CommitMessage(context.Context, wire.RepoRef, string) (string, error) {
	return "Add the fake", nil
}

func (h *FakeCodeHost) Perform(_ context.Context, ref wire.ChangeRef, a wire.ChangeAction) error {
	if !slices.Contains(h.Caps, provider.CapChangeActions) {
		return provider.Unsupported(provider.CapChangeActions)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c, err := h.change(ref.Number)
	if err != nil {
		return err
	}
	switch a.Type {
	case wire.ChangeMerge:
		c.State = "MERGED"
	case wire.ChangeClose:
		c.State = "CLOSED"
	}
	return nil
}

func (h *FakeCodeHost) ChangesOfBranch(_ context.Context, _ wire.RepoRef, branch string) ([]provider.ChangeRequest, error) {
	return h.matches(func(c provider.ChangeRequest) bool { return c.HeadRefName == branch }), nil
}

// DeleteBranch does nothing: the fake has no branches.
func (h *FakeCodeHost) DeleteBranch(context.Context, wire.RepoRef, string) error { return nil }

func (h *FakeCodeHost) DefaultBranch(context.Context, wire.RepoRef) (string, error) {
	return "main", nil
}

func (h *FakeCodeHost) OpenChange(_ context.Context, r wire.RepoRef, d provider.ChangeDraft) (provider.ChangeRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.open(r, d), nil
}

func (h *FakeCodeHost) UpdateChange(_ context.Context, _ wire.RepoRef, number int, d provider.ChangeDraft) (provider.ChangeRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c, err := h.change(number)
	if err != nil {
		return provider.ChangeRequest{}, err
	}
	c.Title, c.Body = d.Title, d.Body
	if d.Base != "" {
		c.BaseRefName = d.Base
	}
	return *c, nil
}

func (h *FakeCodeHost) SearchChanges(_ context.Context, query string, limit int) ([]provider.ChangeRequest, error) {
	out := h.matches(func(c provider.ChangeRequest) bool {
		return strings.Contains(strings.ToLower(c.Title), strings.ToLower(query))
	})
	return out[:min(len(out), limit)], nil
}

func (h *FakeCodeHost) Collaborators(context.Context, wire.RepoRef) ([]wire.PersonRef, error) {
	return []wire.PersonRef{fakePerson}, nil
}

func (h *FakeCodeHost) Checks(context.Context, wire.RepoRef, string) ([]wire.CICheck, error) {
	return []wire.CICheck{{Name: "lint", App: "fake", Kind: wire.CICheckRun, State: wire.CICheckSuccess}}, nil
}

func (h *FakeCodeHost) ChangeFiles(context.Context, wire.ChangeRef) ([]provider.ChangeFile, error) {
	patch := "@@ -1 +1 @@\n-let a = 1\n+let a = 2\n"
	return []provider.ChangeFile{{Path: "fake.go", Status: wire.FileModified, Added: 1, Removed: 1, Patch: &patch}}, nil
}

// admin gives the error of a repo with no admin access. The caller holds mu.
func (h *FakeCodeHost) admin(repo string) error {
	if h.NoAdmin[repo] {
		return &provider.Error{Kind: provider.ErrForbidden}
	}
	return nil
}

func (h *FakeCodeHost) RepoWebhooks(_ context.Context, repo string) ([]provider.RepoWebhook, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.Hooks[repo]), h.admin(repo)
}

// SaveRepoWebhook keeps no delivery: the hook starts again with LastStatus 0.
func (h *FakeCodeHost) SaveRepoWebhook(_ context.Context, repo, id string, s provider.RepoWebhookSpec) (provider.RepoWebhook, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.admin(repo); err != nil {
		return provider.RepoWebhook{}, err
	}
	i := slices.IndexFunc(h.Hooks[repo], func(x provider.RepoWebhook) bool { return x.ID == id })
	switch {
	case id == "":
		h.lastHook++
		i, h.Hooks[repo] = len(h.Hooks[repo]), append(h.Hooks[repo], provider.RepoWebhook{ID: strconv.Itoa(h.lastHook)})
	case i < 0:
		return provider.RepoWebhook{}, notFound()
	}
	hook := provider.RepoWebhook{ID: h.Hooks[repo][i].ID, URL: s.URL, Active: true}
	h.Hooks[repo][i], h.Secrets[repo] = hook, s.Secret
	return hook, nil
}

func (h *FakeCodeHost) DeleteRepoWebhook(_ context.Context, repo, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.admin(repo); err != nil {
		return err
	}
	h.Hooks[repo] = slices.DeleteFunc(h.Hooks[repo], func(x provider.RepoWebhook) bool { return x.ID == id })
	return nil
}
