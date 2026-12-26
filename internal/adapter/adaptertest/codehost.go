package adaptertest

import (
	"context"
	"slices"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/code"
	"github.com/oversire/cli/internal/vendors"
)

type CodeHostOptions struct {
	SHA      string // a commit of the first repo
	ReadOnly bool
}

func (r *Report) changes(list []code.ChangeRequest) {
	for _, c := range list {
		r.Expect(c.Labels != nil, "change #%d has a null list", c.Number)
	}
}

// webhooks lists the hooks of repo. Without readOnly it makes one and deletes it.
func (r *Report) webhooks(ctx context.Context, wm vendors.RepoWebhookManager, repo string, readOnly bool) {
	_, err := wm.RepoWebhooks(ctx, repo)
	if !r.Step("webhooks", err) || readOnly {
		return
	}
	spec := vendors.RepoWebhookSpec{URL: "https://hub.example/hook", Secret: "conformance-secret", Events: []string{"pull_request"}}
	made, err := wm.SaveRepoWebhook(ctx, repo, "", spec)
	if r.Step("make a webhook", err) {
		r.Expect(made.ID != "" && made.Active && made.URL == spec.URL, "the new webhook is %+v", made)
		r.Step("delete a webhook", wm.DeleteRepoWebhook(ctx, repo, made.ID))
	}
}

// CodeHost checks the first repo of h. Without ReadOnly it comments on the first open change.
func CodeHost(ctx context.Context, h code.CodeHost, o CodeHostOptions) error {
	r := &Report{}
	repos, err := h.Repos(ctx)
	if !r.Step("repos", err) {
		return r.Err()
	}
	r.Expect(len(repos) > 0, "no repo")
	if len(repos) == 0 {
		return r.Err()
	}
	repo := repos[0].Ref
	r.Expect(!slices.ContainsFunc(repos, func(x code.Repo) bool { return x.Ref.Account != h.Account() }), "a repo has an other account")
	changes, err := h.Changes(ctx, repo, code.ChangeFilter{Mine: true, ReviewRequested: true, Limit: 5})
	if !r.Step("changes", err) {
		return r.Err()
	}
	r.changes(changes)
	r.Expect(len(changes) <= 5, "changes gave %d for limit 5", len(changes))
	_, err = h.CommitMessage(ctx, repo, o.SHA)
	r.Step("commit message", err)
	r.repoParts(ctx, h, repo, o)
	if len(changes) > 0 {
		r.changeParts(ctx, h, repo, changes[0], o.ReadOnly)
	}
	return r.Err()
}

// repoParts checks the optional parts of h that need only a repo.
func (r *Report) repoParts(ctx context.Context, h code.CodeHost, repo vendors.RepoRef, o CodeHostOptions) {
	if cl, ok := h.(code.CollaboratorLister); ok {
		people, err := cl.Collaborators(ctx, repo)
		if r.Step("collaborators", err) {
			r.Expect(len(people) > 0, "collaborators of %s gave no person", repo.Path)
			r.Expect(!slices.ContainsFunc(people, func(p vendors.PersonRef) bool { return p.ID == "" }), "a collaborator has no id")
		}
	}
	if ol, ok := h.(code.OwnerLister); ok {
		user, _, err := ol.Owners(ctx)
		if r.Step("owners", err) {
			r.Expect(user != "", "owners gave no user")
		}
	}
	if cc, ok := h.(checks.CommitChecker); ok {
		list, err := cc.Checks(ctx, repo, o.SHA)
		if r.Step("checks", err) {
			r.Expect(!slices.ContainsFunc(list, func(c checks.CICheck) bool { return c.App == "github-actions" }),
				"checks of %s list a check of github-actions", o.SHA)
		}
	}
	if op, ok := h.(code.ChangeOpener); ok {
		branch, err := op.DefaultBranch(ctx, repo)
		if r.Step("default branch", err) {
			r.Expect(branch != "", "the default branch has no name")
		}
	}
	if wm, ok := h.(vendors.RepoWebhookManager); ok {
		r.webhooks(ctx, wm, repo.Path, o.ReadOnly)
	}
}

// changeParts checks the parts of h that need an open change c.
func (r *Report) changeParts(ctx context.Context, h code.CodeHost, repo vendors.RepoRef, c code.ChangeRequest, readOnly bool) {
	ref := code.ChangeRef{Repo: repo, Number: c.Number, URL: c.URL}
	if cs, ok := h.(code.ChangeSearcher); ok {
		hits, err := cs.SearchChanges(ctx, c.Title, 5)
		if r.Step("search", err) {
			r.changes(hits)
			r.Expect(len(hits) > 0 && len(hits) <= 5, "search for %q gave %d changes for limit 5", c.Title, len(hits))
		}
	}
	if cf, ok := h.(code.ChangeFilesReader); ok {
		files, err := cf.ChangeFiles(ctx, ref)
		if r.Step("files", err) {
			for _, f := range files {
				r.Expect(f.Path != "", "files of #%d list a file with no path", c.Number)
				r.Expect(f.Status != code.FileRenamed || f.OldPath != "", "files of #%d list a rename with no old path", c.Number)
			}
		}
	}
	comment := code.ChangeAction{Type: code.ChangeComment, Body: "Conformance comment"}
	switch {
	case !slices.Contains(h.Flags(), code.CapChangeActions):
		r.Unsupported("perform without changeActions", h.Perform(ctx, ref, comment), code.CapChangeActions)
	case !readOnly:
		r.Step("perform comment", h.Perform(ctx, ref, comment))
	}
	if bd, ok := h.(code.BranchDeleter); ok {
		heads, err := bd.ChangesOfBranch(ctx, repo, c.HeadRefName)
		if r.Step("changes of the branch", err) {
			r.changes(heads)
			r.Expect(slices.ContainsFunc(heads, func(x code.ChangeRequest) bool { return x.Number == c.Number }),
				"changes of the branch %s do not list #%d", c.HeadRefName, c.Number)
			r.Expect(!slices.ContainsFunc(heads, func(x code.ChangeRequest) bool { return x.HeadRefName != c.HeadRefName }),
				"changes of the branch list an other branch")
		}
	}
}
