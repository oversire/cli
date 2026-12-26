package verify

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// RepoSettings calls GET /v1/verify/settings.
func (h *HomeClient) RepoSettings(ctx context.Context, repo string) (s checks.VerifyRepoSettings, err error) {
	err = h.do(ctx, "GET", "/v1/verify/settings", url.Values{"repo": {repo}}, 0, nil, &s)
	return s, err
}

// Covered calls GET /v1/verify/covered.
func (h *HomeClient) Covered(ctx context.Context, repo, tree string) (a checks.VerifyPushCheckAnswer, err error) {
	err = h.do(ctx, "GET", "/v1/verify/covered", url.Values{"repo": {repo}, "tree": {tree}}, 0, nil, &a)
	return a, err
}

// Statuses calls GET /v1/verify/statuses.
func (h *HomeClient) Statuses(ctx context.Context, repo, sha string) ([]checks.VerifyStatus, error) {
	var p checks.VerifyStatusesPage
	err := h.do(ctx, "GET", "/v1/verify/statuses", url.Values{"repo": {repo}, "sha": {sha}}, 0, nil, &p)
	return p.Statuses, err
}

// AddStatus calls POST /v1/verify/statuses. added is false when home has the record (409).
func (h *HomeClient) AddStatus(ctx context.Context, s checks.VerifyStatus) (added bool, err error) {
	err = h.do(ctx, "POST", "/v1/verify/statuses", nil, 0, s, nil)
	var he *checks.HomeError
	if errors.As(err, &he) && he.Status == statusConflict {
		return false, nil
	}
	return err == nil, err
}

const settingsTTL = 30 * time.Second

type cachedSettings struct {
	at   time.Time
	s    checks.VerifyRepoSettings
	good bool // s is an answer of home
}

// SettingsCache gives the Verify settings of a repo from home. It keeps each answer for 30 s.
type SettingsCache struct {
	Log *slog.Logger

	h     *HomeClient
	clock func() time.Time
	mu    sync.Mutex
	cache map[string]cachedSettings
}

func NewSettingsCache(h *HomeClient, clock func() time.Time) *SettingsCache {
	return &SettingsCache{h: h, clock: clock, cache: map[string]cachedSettings{}}
}

// Get gives the settings of repo. A home error gives the last good answer, else the zero value.
// A repo with no "/" has no settings. The error time counts as an answer time: no new call goes out for 30 s.
func (s *SettingsCache) Get(ctx context.Context, repo string) checks.VerifyRepoSettings {
	if !strings.Contains(repo, "/") {
		return checks.VerifyRepoSettings{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	c, ok := s.cache[repo]
	if ok && now.Sub(c.at) < settingsTTL {
		return c.s
	}
	cctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	got, err := s.h.RepoSettings(cctx, repo)
	if err != nil {
		log := s.Log
		if log == nil {
			log = slog.Default()
		}
		log.DebugContext(ctx, "verify: cannot read the repo settings", "repo", repo, "err", err)
		c.at = now
		s.cache[repo] = c
		if !c.good {
			return checks.VerifyRepoSettings{}
		}
		return c.s
	}
	s.cache[repo] = cachedSettings{at: now, s: got, good: true}
	return got
}
