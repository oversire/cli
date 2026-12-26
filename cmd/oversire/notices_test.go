package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/flow/queue"
	"github.com/oversire/cli/internal/notify/problems"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/work"

	"github.com/oversire/cli/internal/code/openin"
	"github.com/oversire/cli/internal/notify/light"
	"github.com/oversire/cli/internal/notify/notices"
	"github.com/oversire/cli/internal/notify/popover"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/server"
)

func TestNoticeCommands(t *testing.T) {
	c, out, _ := testCLI(t, "")
	srv := server.NewServer(config.ServeConfig{}, nil, nil, nil, nil, nil)
	now := func() time.Time { return time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC) }
	var sent []string
	srv.Handle(server.Route{Pattern: "POST /v1/sessions/{id}/resume", Access: server.Member, Handle: func(_ http.ResponseWriter, r *http.Request) {
		sent = append(sent, r.URL.Path)
	}})
	needs := func(context.Context) work.NeedsList {
		return work.NeedsList{Rows: []work.NeedsRow{{ID: "needsInput|A-1|1", Kind: work.NeedsInput, Key: "A-1", Title: "Fix it", At: now(),
			Page: "session/s-1", Acts: []work.NeedsAct{{Label: "Resume", Path: "/v1/sessions/s-1/resume"}}}}}
	}
	desk := notices.NewDesk(notices.Sources{
		Home: func() bool { return true },
		Settings: func() settings.Settings {
			return settings.Settings{Notices: settings.NoticeSettings{Items: settings.ItemNotices{AgentWaiting: true}}}
		},
		Needs:    needs,
		Problems: func() []problems.Problem { return nil },
		Joins:    func() []fleet.Pending { return nil },
		Runs:     func(context.Context) []checks.VerifyRun { return nil },
	}, webserver.NewNotifyClients(srv), now)
	empty := func() map[string][]checks.CIRun { return nil }
	statusLight := light.NewLight(light.Sources{Needs: needs, Runs: empty, Ignored: func() map[string]checks.IgnoredFailure { return nil },
		Tests:   func(context.Context) []checks.VerifyRun { return nil },
		Limits:  func() agent.AgentAccountsPage { return agent.AgentAccountsPage{} },
		Problem: func() int { return 0 }, Unread: func() int { return 0 },
		Shots: func() int { return 0 }}, webserver.NewNotifyClients(srv), now)
	pop := popover.NewBuilder(popover.Sources{Needs: needs, Runs: empty, Sessions: func(context.Context) []session.DaemonSession { return nil },
		Projects: func() []work.Snap { return nil }, Lanes: func() []queue.QueueLane { return nil }, Plans: func() int { return 0 },
		Accounts: func() agent.AgentAccountsPage { return agent.AgentAccountsPage{} }, Pace: func() pace.PacePage { return pace.PacePage{} },
		Keep: desk.Keep}, now)
	same := func(h http.HandlerFunc) http.HandlerFunc { return h }
	mux := http.NewServeMux()
	for _, routes := range [][]server.Route{webserver.NoticeRoutes(desk, srv.Do, same), webserver.StatusLightRoutes(statusLight, same),
		webserver.PopoverRoutes(pop, same), webserver.NewHandoffs(now).Routes(),
		webserver.NewOpenRoutes(openin.Folders{Machine: "mbp", GOOS: "plan9", Logs: t.TempDir()}).Routes()} {
		for _, r := range routes {
			mux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
				r.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
			})
		}
	}
	fakeDaemon(t, c, mux)
	for _, step := range []struct {
		args, want string
		code       int
	}{
		{args: "notice ls", want: "No notice is open."},
		{args: "notice test", want: "No client can show a notice now.", code: 1},
		{args: "notice ls", want: "OverSire test notice"},
		{args: "light", want: "No runs · 1 session waits"},
		{args: "light --json", want: `"state": "none"`},
		{args: "popover", want: "Resume"},
		{args: "popover --tab limits", want: "== Limits\n"},
		{args: "notice press need:A-1 resume", want: "Done."},
		{args: "notice press need:A-1 nothing", want: "no such button", code: 1},
		{args: "open-in finder --logs", want: "This machine cannot open it in a finder.", code: 1},
		{args: "open-in vim --logs", want: "usage:", code: 2},
		{args: "popover --tab all", want: "usage:", code: 2},
	} {
		out.Reset()
		err := c.dispatch(context.Background(), strings.Fields(step.args))
		text := out.String()
		if err != nil {
			text += err.Error()
		}
		if (err == nil) != (step.code == 0) || step.code == 2 && exitCode(err) != 2 || !strings.Contains(text, step.want) {
			t.Fatalf("%s: %v %q", step.args, err, text)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("sent %v", sent)
	}
}
