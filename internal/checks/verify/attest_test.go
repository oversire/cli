package verify

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/gitwatch"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type attestGit struct{ remote string }

func (g attestGit) Run(_ context.Context, _ string, _ []string, args ...string) (string, error) {
	switch strings.Join(args, " ") {
	case "remote get-url origin":
		return g.remote, nil
	case "rev-parse c1^{tree}":
		return "t1", nil
	}
	return "", errors.New("unknown " + strings.Join(args, " "))
}

type fakeGH struct {
	mu    sync.Mutex
	posts []StatusPost
	err   error
}

func (f *fakeGH) PostStatus(_ context.Context, repo, sha string, p StatusPost) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if repo != "o/r" || sha != "c1" {
		return errors.New("wrong commit " + repo + " " + sha)
	}
	f.posts = append(f.posts, p)
	return nil
}

type statusRows struct{ got []wire.VerifyStatus }

func (s *statusRows) OnStatus(_ context.Context, st wire.VerifyStatus) { s.got = append(s.got, st) }

type attestRig struct {
	l    *Ledger
	a    *Attestor
	gh   *fakeGH
	rows *statusRows
	move func(time.Duration)
	sets fixedSettings
	push gitwatch.Push
}

func newAttestRig(t *testing.T, remote string) *attestRig {
	t.Helper()
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp", home: "mbp"}
	fwd := webserver.NewForward(g, http.DefaultClient)
	r := &attestRig{l: l, gh: &fakeGH{}, rows: &statusRows{}, push: gitwatch.Push{Dir: "/w", Remote: "origin", Branch: "main", SHA: "c1"}}
	r.sets = fixedSettings{"o/r": settings(wire.VerifyJobCover{Job: "test", Commands: []string{"go test ./..."}},
		wire.VerifyJobCover{Job: "lint", Commands: []string{"cli:make lint"}})}
	srv := newLateServer(t)
	settingsRoute := server.Route{Pattern: "GET /v1/verify/settings", Access: server.Member, Handle: func(w http.ResponseWriter, req *http.Request) {
		s, _ := r.sets.Settings(req.URL.Query().Get("repo"))
		server.WriteJSON(w, http.StatusOK, s)
	}}
	srv.Mount(NewRepoRoutes(l, r.sets, fwd, func() string { return "mbp" }).Routes(), NewLedgerRoutes(l, fwd, func() string { return "mbp" }, nil).Routes(),
		[]server.Route{settingsRoute})
	clock, move := fixedClock(t0)
	r.move = move
	r.a = NewAttestor(attestGit{remote: remote}, testHome(g, srv.URL), r.gh, r.rows, "mbp", clock, nil)
	return r
}

// drain attests the queued pushes.
func (r *attestRig) drain() {
	for {
		select {
		case p := <-r.a.jobs:
			r.a.attest(context.Background(), p)
		default:
			return
		}
	}
}

func TestAttestPostsCoveredJobs(t *testing.T) {
	r := newAttestRig(t, "git@github.com:o/r.git")
	addRuns(t, r.l, pass("vr_1", "", "go test ./... -run Secret"), pass("vr_2", "", "go test ./..."))
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if len(r.gh.posts) != 1 {
		t.Fatalf("%+v", r.gh.posts)
	}
	p := r.gh.posts[0]
	if p.State != "success" || p.Context != "oversire/verify/test" || p.Description != "Local pass on mbp, 1m30s, 2026-12-03 10:01 UTC" {
		t.Fatalf("%+v", p)
	}
	if strings.Contains(p.Description, "go test") || len(p.Description) > 140 {
		t.Fatalf("the text has the command: %q", p.Description)
	}
	if got, _ := r.l.Statuses(context.Background(), "o/r", "c1"); len(got) != 1 || got[0].Run != "vr_2" || got[0].Tree != "t1" {
		t.Fatalf("%+v", got)
	}
}

func TestAttestSkipsNonGitHub(t *testing.T) {
	r := newAttestRig(t, "git@gitlab.com:o/r.git")
	addRuns(t, r.l, pass("vr_1", "", "go test ./..."))
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if len(r.gh.posts) != 0 {
		t.Fatalf("%+v", r.gh.posts)
	}
}

func TestAttestOtherMachinePosted(t *testing.T) {
	r := newAttestRig(t, "https://github.com/o/r")
	addRuns(t, r.l, pass("vr_1", "", "go test ./..."))
	if _, err := r.l.AddStatus(context.Background(), wire.VerifyStatus{Repo: "o/r", SHA: "c1", Job: "test", Run: "vr_1", Machine: "mba", At: t0}); err != nil {
		t.Fatal(err)
	}
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if len(r.gh.posts) != 0 || len(r.rows.got) != 0 {
		t.Fatalf("%+v %+v", r.gh.posts, r.rows.got)
	}
}

func TestAttestGHErrorWritesNoRecord(t *testing.T) {
	r := newAttestRig(t, "https://github.com/o/r")
	r.gh.err = errors.New("gh: not logged in")
	addRuns(t, r.l, pass("vr_1", "", "go test ./..."))
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if got, _ := r.l.Statuses(context.Background(), "o/r", "c1"); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
	r.gh.err = nil
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if len(r.gh.posts) != 1 {
		t.Fatalf("no second try: %+v", r.gh.posts)
	}
}

func TestAttestAfterLatePass(t *testing.T) {
	r := newAttestRig(t, "https://github.com/o/r")
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if len(r.gh.posts) != 0 {
		t.Fatalf("%+v", r.gh.posts)
	}
	r.move(30 * time.Minute)
	late := pass("vr_1", "cli", "make lint")
	addRuns(t, r.l, late)
	r.a.OnRunEnd(context.Background(), late)
	r.drain()
	if len(r.gh.posts) != 1 || r.gh.posts[0].Context != "oversire/verify/lint" {
		t.Fatalf("%+v", r.gh.posts)
	}
}

func TestAttestForgetsOldPushes(t *testing.T) {
	r := newAttestRig(t, "https://github.com/o/r")
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	r.move(61 * time.Minute)
	late := pass("vr_1", "", "go test ./...")
	addRuns(t, r.l, late)
	r.a.OnRunEnd(context.Background(), late)
	r.drain()
	if len(r.gh.posts) != 0 {
		t.Fatalf("%+v", r.gh.posts)
	}
}

func TestAttestWritesTheRow(t *testing.T) {
	r := newAttestRig(t, "https://github.com/o/r")
	addRuns(t, r.l, pass("vr_1", "", "go test ./..."))
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if len(r.rows.got) != 1 || r.rows.got[0].Job != "test" || r.rows.got[0].SHA != "c1" || r.rows.got[0].Machine != "mbp" {
		t.Fatalf("%+v", r.rows.got)
	}
	r.a.OnPush(context.Background(), r.push)
	r.drain()
	if len(r.rows.got) != 1 || len(r.gh.posts) != 1 {
		t.Fatalf("a second push posts again: %+v", r.gh.posts)
	}
}
