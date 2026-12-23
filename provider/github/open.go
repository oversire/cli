package github

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const readyMutation = `mutation($id: ID!) { markPullRequestReadyForReview(input: { pullRequestId: $id }) { pullRequest { number } } }`

// writtenPull is the answer of a write of a pull request.
type writtenPull struct {
	restPull
	NodeID string `json:"node_id"`
}

func (h *CodeHost) DefaultBranch(ctx context.Context, r wire.RepoRef) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := h.client.Get(ctx, "repos/"+r.Path, &repo); err != nil {
		return "", err
	}
	if repo.DefaultBranch == "" {
		return "", provider.Decoding("no default branch in the answer")
	}
	return repo.DefaultBranch, nil
}

// OpenChange updates the open pull request of the head when there is one.
func (h *CodeHost) OpenChange(ctx context.Context, r wire.RepoRef, d provider.ChangeDraft) (provider.ChangeRequest, error) {
	base := d.Base
	if base == "" {
		var err error
		if base, err = h.DefaultBranch(ctx, r); err != nil {
			return provider.ChangeRequest{}, err
		}
	}
	var p writtenPull
	err := h.client.Send(ctx, http.MethodPost, "repos/"+r.Path+"/pulls",
		map[string]any{"head": d.Head, "base": base, "title": d.Title, "body": d.Body, "draft": false}, &p)
	if provider.Code(err) == "422" && strings.Contains(err.Error(), "already exists") {
		list, listErr := h.ChangesOfBranch(ctx, r, d.Head)
		if listErr != nil {
			return provider.ChangeRequest{}, listErr
		}
		if i := slices.IndexFunc(list, func(c provider.ChangeRequest) bool { return c.State == "OPEN" }); i >= 0 {
			return h.UpdateChange(ctx, r, list[i].Number, d)
		}
	}
	if err != nil {
		return provider.ChangeRequest{}, err
	}
	if p.Number == 0 {
		return provider.ChangeRequest{}, provider.Decoding("no pull request in the answer")
	}
	return p.change(), nil
}

// UpdateChange also makes a draft ready for review.
func (h *CodeHost) UpdateChange(ctx context.Context, r wire.RepoRef, number int, d provider.ChangeDraft) (provider.ChangeRequest, error) {
	body := map[string]string{"title": d.Title, "body": d.Body}
	if d.Base != "" {
		body["base"] = d.Base
	}
	var p writtenPull
	if err := h.client.Send(ctx, http.MethodPatch, fmt.Sprintf("repos/%s/pulls/%d", r.Path, number), body, &p); err != nil {
		return provider.ChangeRequest{}, err
	}
	if p.Number == 0 {
		return provider.ChangeRequest{}, provider.Decoding("no pull request in the answer")
	}
	c := p.change()
	if !c.IsDraft {
		return c, nil
	}
	if p.NodeID == "" {
		return provider.ChangeRequest{}, provider.Decoding("no node id in the answer")
	}
	// The mutation is a write, so it goes before the reads.
	var ready struct{}
	if err := h.client.graphQL(provider.WithUser(ctx), readyMutation, map[string]any{"id": p.NodeID}, &ready); err != nil {
		return provider.ChangeRequest{}, err
	}
	c.IsDraft = false
	return c, nil
}
