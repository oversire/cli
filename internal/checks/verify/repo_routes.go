package verify

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
)

// RepoSettings gives the Verify settings of a repo (testmap.Book).
type RepoSettings interface {
	Settings(repo string) (checks.VerifyRepoSettings, error)
}

// RepoRoutes are the CI attestation routes of home: GET /v1/verify/covered and GET|POST /v1/verify/statuses.
// A member forwards them. The repo is a query value, so a path with more than two parts fits.
type RepoRoutes struct {
	l        *Ledger
	settings RepoSettings
	fwd      *webserver.Forward
	self     func() string
}

func NewRepoRoutes(l *Ledger, settings RepoSettings, fwd *webserver.Forward, self func() string) *RepoRoutes {
	return &RepoRoutes{l: l, settings: settings, fwd: fwd, self: self}
}

func (rr *RepoRoutes) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/verify/covered", Access: server.Member, Handle: rr.fwd.Wrap(rr.covered)},
		{Pattern: "GET /v1/verify/statuses", Access: server.Member, Handle: rr.fwd.Wrap(rr.statuses)},
		{Pattern: "POST /v1/verify/statuses", Access: server.Member, Handle: rr.fwd.Wrap(rr.addStatus)},
	}
}

func repoQuery(w http.ResponseWriter, r *http.Request, other string) (repo, value string, ok bool) {
	q := r.URL.Query()
	repo, value = strings.TrimSpace(q.Get("repo")), strings.TrimSpace(q.Get(other))
	if !strings.Contains(strings.Trim(repo, "/"), "/") || value == "" {
		server.WriteError(w, http.StatusBadRequest, "Give repo=owner/name and "+other+".")
		return "", "", false
	}
	return repo, value, true
}

func (rr *RepoRoutes) covered(w http.ResponseWriter, r *http.Request) {
	repo, tree, ok := repoQuery(w, r, "tree")
	if !ok {
		return
	}
	s, err := rr.settings.Settings(repo)
	if err != nil {
		server.Fail(w, err)
		return
	}
	a, err := rr.l.PushCheck(r.Context(), tree, s)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, a)
}

func (rr *RepoRoutes) statuses(w http.ResponseWriter, r *http.Request) {
	repo, sha, ok := repoQuery(w, r, "sha")
	if !ok {
		return
	}
	list, err := rr.l.Statuses(r.Context(), repo, sha)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, checks.VerifyStatusesPage{Statuses: list})
}

func (rr *RepoRoutes) addStatus(w http.ResponseWriter, r *http.Request) {
	c := callerOf(r)
	if !c.Loopback && !c.IsDaemon() {
		server.WriteError(w, http.StatusForbidden, "Only a daemon can write a status record.")
		return
	}
	var s checks.VerifyStatus
	if !server.Decode(w, r, maxRequest, "", &s) {
		return
	}
	if s.Repo == "" || s.SHA == "" || s.Job == "" || s.Run == "" || s.At.IsZero() {
		server.WriteError(w, http.StatusBadRequest, "The status record needs a repo, a sha, a job, a run and a time.")
		return
	}
	if s.Machine == "" {
		if c.Loopback {
			s.Machine = rr.self()
		} else {
			s.Machine = c.Machine
		}
	}
	added, err := rr.l.AddStatus(r.Context(), s)
	if err != nil {
		server.Fail(w, err)
		return
	}
	if !added {
		server.WriteError(w, http.StatusConflict, "A daemon posted this status before.")
		return
	}
	server.WriteJSON(w, http.StatusCreated, s)
}

// RepoSettings calls GET /v1/verify/settings.
func (h *HomeClient) RepoSettings(ctx context.Context, repo string) (s checks.VerifyRepoSettings, err error) {
	err = h.do(ctx, http.MethodGet, "/v1/verify/settings", url.Values{"repo": {repo}}, 0, nil, &s)
	return s, err
}

// Covered calls GET /v1/verify/covered.
func (h *HomeClient) Covered(ctx context.Context, repo, tree string) (a checks.VerifyPushCheckAnswer, err error) {
	err = h.do(ctx, http.MethodGet, "/v1/verify/covered", url.Values{"repo": {repo}, "tree": {tree}}, 0, nil, &a)
	return a, err
}

// Statuses calls GET /v1/verify/statuses.
func (h *HomeClient) Statuses(ctx context.Context, repo, sha string) ([]checks.VerifyStatus, error) {
	var p checks.VerifyStatusesPage
	err := h.do(ctx, http.MethodGet, "/v1/verify/statuses", url.Values{"repo": {repo}, "sha": {sha}}, 0, nil, &p)
	return p.Statuses, err
}

// AddStatus calls POST /v1/verify/statuses. added is false when home has the record (409).
func (h *HomeClient) AddStatus(ctx context.Context, s checks.VerifyStatus) (added bool, err error) {
	err = h.do(ctx, http.MethodPost, "/v1/verify/statuses", nil, 0, s, nil)
	var he *HomeError
	if errors.As(err, &he) && he.Status == http.StatusConflict {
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
		log.Debug("verify: cannot read the repo settings", "repo", repo, "err", err)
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
