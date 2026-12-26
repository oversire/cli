package github

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/oversire/cli/internal/vendors"
)

type repoHook struct {
	ID     int64 `json:"id"`
	Active bool  `json:"active"`
	Config struct {
		URL string `json:"url"`
	} `json:"config"`
	LastResponse struct {
		Code int `json:"code"` // null before the first delivery
	} `json:"last_response"`
}

func (h repoHook) webhook() vendors.RepoWebhook {
	return vendors.RepoWebhook{ID: strconv.FormatInt(h.ID, 10), URL: h.Config.URL, Active: h.Active, LastStatus: h.LastResponse.Code}
}

// RepoWebhooks needs admin access to the repo. GitHub answers 404 or 403 with none.
func (h *CodeHost) RepoWebhooks(ctx context.Context, repo string) ([]vendors.RepoWebhook, error) {
	var hooks []repoHook
	if err := h.client.Get(ctx, "repos/"+repo+"/hooks?per_page=100", &hooks); err != nil {
		return nil, err
	}
	out := []vendors.RepoWebhook{}
	for _, hook := range hooks {
		out = append(out, hook.webhook())
	}
	return out, nil
}

// SaveRepoWebhook sends a ping after the save, so that the hook has a first delivery.
func (h *CodeHost) SaveRepoWebhook(ctx context.Context, repo, id string, s vendors.RepoWebhookSpec) (vendors.RepoWebhook, error) {
	// The secret is in the body, which gh reads from stdin.
	body := map[string]any{"name": "web", "active": true, "events": s.Events,
		"config": map[string]string{"url": s.URL, "content_type": "json", "secret": s.Secret, "insecure_ssl": "0"}}
	method, path := http.MethodPost, "repos/"+repo+"/hooks"
	if id != "" {
		method, path = http.MethodPatch, path+"/"+id
	}
	var saved repoHook
	if err := h.client.Send(ctx, method, path, body, &saved); err != nil {
		return vendors.RepoWebhook{}, err
	}
	if saved.ID == 0 {
		return vendors.RepoWebhook{}, vendors.Decoding("GitHub gave no id for the webhook")
	}
	// The hook is saved. A lost ping does not undo that.
	if err := h.client.Send(ctx, http.MethodPost, "repos/"+repo+"/hooks/"+strconv.FormatInt(saved.ID, 10)+"/pings", nil, nil); err != nil {
		h.client.env.Log.Warn("github: no ping", "repo", repo, "err", err) //nolint:sloglint // the line stays as it was
	}
	return saved.webhook(), nil
}

func (h *CodeHost) DeleteRepoWebhook(ctx context.Context, repo, id string) error {
	err := h.client.Send(ctx, http.MethodDelete, "repos/"+repo+"/hooks/"+id, nil, nil)
	if errors.Is(err, vendors.ErrNotFound) {
		return nil
	}
	return err
}
