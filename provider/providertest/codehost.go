package providertest

import (
	"context"
	"slices"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

type CodeHostOptions struct {
	SHA      string // a commit of the first repo
	ReadOnly bool
}

func (r *report) changes(list []provider.ChangeRequest) {
	for _, c := range list {
		r.expect(c.Labels != nil, "change #%d has a null list", c.Number)
	}
}

// webhooks lists the hooks of repo. Without readOnly it makes one and deletes it.
func (r *report) webhooks(ctx context.Context, wm provider.RepoWebhookManager, repo string, readOnly bool) {
	_, err := wm.RepoWebhooks(ctx, repo)
	if !r.step("webhooks", err) || readOnly {
		return
	}
	spec := provider.RepoWebhookSpec{URL: "https://hub.example/hook", Secret: "conformance-secret", Events: []string{"pull_request"}}
	made, err := wm.SaveRepoWebhook(ctx, repo, "", spec)
	if r.step("make a webhook", err) {
		r.expect(made.ID != "" && made.Active && made.URL == spec.URL, "the new webhook is %+v", made)
		r.step("delete a webhook", wm.DeleteRepoWebhook(ctx, repo, made.ID))
	}
}

// CodeHost checks the first repo of h. Without ReadOnly it comments on the first open change.
func CodeHost(ctx context.Context, h provider.CodeHost, o CodeHostOptions) error {
	r := &report{}
	r.flags(h)
	repos, err := h.Repos(ctx)
	if !r.step("repos", err) {
		return r.err()
	}
	r.expect(len(repos) > 0, "no repo")
	if len(repos) == 0 {
		return r.err()
	}
	repo := repos[0].Ref
	r.expect(!slices.ContainsFunc(repos, func(x provider.Repo) bool { return x.Ref.Account != h.Account() }), "a repo has an other account")
	changes, err := h.Changes(ctx, repo, provider.ChangeFilter{Mine: true, ReviewRequested: true, Limit: 5})
	if !r.step("changes", err) {
		return r.err()
	}
	r.changes(changes)
	r.expect(len(changes) <= 5, "changes gave %d for limit 5", len(changes))
	_, err = h.CommitMessage(ctx, repo, o.SHA)
	r.step("commit message", err)
	if cl, ok := h.(provider.CollaboratorLister); ok {
		people, err := cl.Collaborators(ctx, repo)
		if r.step("collaborators", err) {
			r.expect(len(people) > 0, "collaborators of %s gave no person", repo.Path)
			r.expect(!slices.ContainsFunc(people, func(p wire.PersonRef) bool { return p.ID == "" }), "a collaborator has no id")
		}
	}
	if ol, ok := h.(provider.OwnerLister); ok {
		user, _, err := ol.Owners(ctx)
		if r.step("owners", err) {
			r.expect(user != "", "owners gave no user")
		}
	}
	if cc, ok := h.(provider.CommitChecker); ok {
		checks, err := cc.Checks(ctx, repo, o.SHA)
		if r.step("checks", err) {
			r.expect(!slices.ContainsFunc(checks, func(c wire.CICheck) bool { return c.App == "github-actions" }),
				"checks of %s list a check of github-actions", o.SHA)
		}
	}
	if op, ok := h.(provider.ChangeOpener); ok {
		branch, err := op.DefaultBranch(ctx, repo)
		if r.step("default branch", err) {
			r.expect(branch != "", "the default branch has no name")
		}
	}
	if wm, ok := h.(provider.RepoWebhookManager); ok {
		r.webhooks(ctx, wm, repo.Path, o.ReadOnly)
	}
	if len(changes) == 0 {
		return r.err()
	}
	c := changes[0]
	ref := wire.ChangeRef{Repo: repo, Number: c.Number, URL: c.URL}
	if cs, ok := h.(provider.ChangeSearcher); ok {
		hits, err := cs.SearchChanges(ctx, c.Title, 5)
		if r.step("search", err) {
			r.changes(hits)
			r.expect(len(hits) > 0 && len(hits) <= 5, "search for %q gave %d changes for limit 5", c.Title, len(hits))
		}
	}
	if cf, ok := h.(provider.ChangeFilesReader); ok {
		files, err := cf.ChangeFiles(ctx, ref)
		if r.step("files", err) {
			for _, f := range files {
				r.expect(f.Path != "", "files of #%d list a file with no path", c.Number)
				r.expect(f.Status != wire.FileRenamed || f.OldPath != "", "files of #%d list a rename with no old path", c.Number)
			}
		}
	}
	comment := wire.ChangeAction{Type: wire.ChangeComment, Body: "Conformance comment"}
	switch {
	case !provider.Has(h, provider.CapChangeActions):
		r.unsupported("perform without changeActions", h.Perform(ctx, ref, comment), provider.CapChangeActions)
	case !o.ReadOnly:
		r.step("perform comment", h.Perform(ctx, ref, comment))
	}
	if bd, ok := h.(provider.BranchDeleter); ok {
		heads, err := bd.ChangesOfBranch(ctx, repo, c.HeadRefName)
		if r.step("changes of the branch", err) {
			r.changes(heads)
			r.expect(slices.ContainsFunc(heads, func(x provider.ChangeRequest) bool { return x.Number == c.Number }),
				"changes of the branch %s do not list #%d", c.HeadRefName, c.Number)
			r.expect(!slices.ContainsFunc(heads, func(x provider.ChangeRequest) bool { return x.HeadRefName != c.HeadRefName }),
				"changes of the branch list an other branch")
		}
	}
	return r.err()
}
