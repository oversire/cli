package actions

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/adapter/github"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/vendors"
)

var t0 = time.Date(2026, 10, 16, 10, 0, 0, 0, time.UTC)

const base = "repos/acme/app/"

// rig is one login with an injected clock. A wait of the gate moves the clock.
type rig struct {
	mu      sync.Mutex
	now     time.Time
	answers *adaptertest.Answers
	env     github.Env
}

func newRig(t *testing.T) *rig {
	r := &rig{now: t0, answers: adaptertest.NewAnswers()}
	gates := vendors.NewGates(vendors.GatesOptions{Now: r.clock, Sleep: func(_ context.Context, d time.Duration) error {
		r.advance(d)
		return nil
	}})
	r.env = github.Env{
		Runner: adaptertest.GH(r.answers), Gates: gates, CacheDir: t.TempDir(), Now: r.clock,
		Log: slog.New(slog.DiscardHandler),
	}
	return r
}

func (r *rig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

func (r *rig) ci() *CI { return New(account(), r.env) }

// on gives the answers of a path below the repository.
func (r *rig) on(method, path string, as ...adaptertest.Answer) {
	r.answers.On(method, base+path, as...)
}

// calls gives "METHOD path body" of each request.
func (r *rig) calls() []string {
	var out []string
	for _, q := range r.answers.Requests() {
		call := q.Method + " " + q.URL.String()
		if q.Body != nil {
			body, _ := io.ReadAll(q.Body)
			if len(body) > 0 {
				call += " " + string(body)
			}
		}
		out = append(out, call)
	}
	return out
}

func account() vendors.Account {
	return vendors.Account{ID: vendors.AccountID{Provider: "github-actions", ID: "acme"}, Values: map[string]string{"repos": "acme/app"}}
}

func runRef(c *CI, id string) checks.RunRef {
	repo := c.RepoRef("acme/app")
	return checks.RunRef{Account: c.Account(), Repo: &repo, ID: id, Attempt: 1}
}

// reply is an answer with a quota. etag "" sends no ETag.
func reply(status int, body, etag string) adaptertest.Answer {
	h := http.Header{}
	h.Set("X-Ratelimit-Limit", "5000")
	h.Set("X-Ratelimit-Remaining", "4900")
	h.Set("X-Ratelimit-Reset", strconv.FormatInt(t0.Add(time.Hour).Unix(), 10))
	if etag != "" {
		h.Set("Etag", etag)
	}
	return adaptertest.Answer{Status: status, Header: h, Body: body}
}

func ok(body string) adaptertest.Answer { return reply(200, body, "") }
