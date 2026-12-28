package conduct_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/conduct"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/usage"
)

var (
	t0, t2                     = conduct.T0, conduct.T2
	run, ids, clone            = conduct.RigRun, conduct.IDs, conduct.Clone
	gitRoot, gitAt, linkTarget = conduct.GitRoot, conduct.GitAt, conduct.LinkTarget
)

// homeIs is a ci.HomeFinder. An empty base means that this machine is home.
type homeIs struct{ base, home string }

func (h homeIs) MirrorHome() (string, string, bool) { return h.base, "tok", h.base == "" }
func (h homeIs) Info() (string, string)             { return "g", cmp.Or(h.home, "mbp") }
func (h homeIs) Self() fleet.GroupMember            { return fleet.GroupMember{Machine: "mini"} }

// serve puts the routes on a loopback mux and on a Tailscale mux, as the server does.
// On Tailscale, "Bearer good" is an app and "Bearer peer" is the daemon of mini, which forwards with "tok".
func serve(t *testing.T, routes []server.Route) (loop, tailnet string) {
	t.Helper()
	loopMux, netMux := http.NewServeMux(), http.NewServeMux()
	peer := server.Caller{DeviceID: "D2", Name: "mini", Kind: string(fleet.DeviceDaemon), Machine: "mini"}
	callers := map[string]server.Caller{
		"Bearer good": {DeviceID: "D1", Name: "mba app", Kind: string(fleet.DeviceApp), Machine: "mba"},
		"Bearer peer": peer, "Bearer tok": peer,
	}
	for _, r := range routes {
		if r.Access != server.Member {
			t.Fatalf("%s is not for members", r.Pattern)
		}
		loopMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
		})
		netMux.HandleFunc(r.Pattern, func(w http.ResponseWriter, req *http.Request) {
			c, ok := callers[req.Header.Get("Authorization")]
			if !ok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			r.Handle(w, req.WithContext(server.WithCaller(req.Context(), c)))
		})
	}
	l, n := httptest.NewServer(loopMux), httptest.NewServer(netMux)
	t.Cleanup(func() { l.Close(); n.Close() })
	return l.URL, n.URL
}

func send(t *testing.T, method, url, body string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

// homeEngine is an engine on a temporary core.db with the runs, as the daemon makes it at its start.
func homeEngine(t *testing.T, runs ...conduct.ConductRun) *conduct.Engine {
	t.Helper()
	s := conduct.NewStore(fleettest.DB(t, t.TempDir()), t.TempDir())
	for _, r := range runs {
		if err := s.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	e := conduct.NewEngine(s, nil, nil, nil)
	e.Log = slog.New(slog.DiscardHandler)
	return e
}

// fakeSessions is a Picker and a Launcher. It keeps the launch that it got.
type fakeSessions struct {
	rt        string
	pickErr   error
	launchErr error
	launch    *session.LaunchRequest
	order     runtime.Order
}

func (s *fakeSessions) Pick(context.Context, string) (string, error) { return s.rt, s.pickErr }

func (s *fakeSessions) Launch(_ context.Context, rt string, o runtime.Order, r session.LaunchRequest) (runtime.Started, error) {
	s.launch, s.order = &r, o
	return runtime.Started{Session: session.SessionRef{ID: "ses_1"}, PaneKey: "pane-1"}, s.launchErr
}

// launchBody is the body of a launch of the conductor of the epic 4a44bd on a machine.
func launchBody(machine string) string {
	return `{"scope":{"kind":"epic","project":"OVERSIRE","shortId":"4a44bd","item":"EPIC-7C21B1F0C2D4","title":"Critical path"},"machine":"` + machine +
		`","root":"/Users/fritz/Projects/oversire-workspace","repos":["cli"],"slots":4,"workers":"subagent","gates":{"merge":"touched","finish":"merge","extra":[]},` +
		`"conductor":{"harness":"opencode","model":"glm-5.4","account":"opencode:glm"},"launch":true}`
}

func TestRoutesLaunchStartsTheConductorSession(t *testing.T) {
	e := homeEngine(t)
	s := &fakeSessions{rt: "orca"}
	loop, tailnet := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp").WithLaunch(s, s), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).WithHome(homeIs{}).Routes())
	code, body := send(t, "POST", loop+"/v1/runs", launchBody("mbp"))
	var got conduct.ConductLaunched
	if code != 202 || json.Unmarshal([]byte(body), &got) != nil || got.Machine != "mbp" || got.Session != "pane-1" || got.Key != "conduct:r-4a44bd" || got.Scope.ShortID != "4a44bd" {
		t.Fatalf("%d %s", code, body)
	}
	// The conductor is a keyed session in the root, with the harness and the model of the start, and a prompt that
	// runs the start with the same choices. The daemon saves no run.
	if l := s.launch; l == nil || l.Key != "conduct:r-4a44bd" || !l.InPlace || l.Repo != "/Users/fritz/Projects/oversire-workspace" || l.Agent != "opencode" || l.Model != "glm-5.4" ||
		!strings.Contains(l.Prompt, "`oversire conduct start 4a44bd` with these flags: --conductor opencode:glm-5.4 --machine mbp --slots 4 --workers subagent --repos cli") ||
		!strings.Contains(l.Prompt, "`oversire conduct playbook --run r-4a44bd`") {
		t.Fatalf("%+v", l)
	}
	if !strings.HasPrefix(s.order.ID, "conduct-r-4a44bd-") || !s.order.ExpiresAt.After(time.Now()) || len(e.List(false, "")) != 0 {
		t.Fatalf("%+v %d runs", s.order, len(e.List(false, "")))
	}
	// An app on the group launches too. A daemon that does not forward a CLI call is refused.
	if code, _ := send(t, "POST", tailnet+"/v1/runs", launchBody("mbp"), "Authorization", "Bearer good"); code != 202 {
		t.Fatal("an app on Tailscale", code)
	}
	if code, body := send(t, "POST", tailnet+"/v1/runs", launchBody("mbp"), "Authorization", "Bearer peer"); code != 403 || body != `{"error":"Only an app or the CLI changes a run."}` {
		t.Fatal("a daemon", code, body)
	}
	// Home (here mini) sends the launch of a run whose conductor is on this machine, and no other write.
	_, fromHome := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp").WithLaunch(s, s), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).WithHome(homeIs{home: "mini"}).Routes())
	if code, body := send(t, "POST", fromHome+"/v1/runs", launchBody("mbp"), "Authorization", "Bearer peer"); code != 202 {
		t.Fatal("home", code, body)
	}
	if code, body := send(t, "POST", fromHome+"/v1/runs", strings.Replace(launchBody("mbp"), `,"launch":true`, "", 1), "Authorization", "Bearer peer"); code != 403 {
		t.Fatal("a start of home", code, body)
	}
	// A launch that cannot start is a 502 with the text of the runtime. A daemon with no launcher answers 503.
	s.launchErr = errors.New("No agent runtime runs on this machine.")
	if code, body := send(t, "POST", loop+"/v1/runs", launchBody("mbp")); code != 502 || !strings.Contains(body, "No agent runtime") {
		t.Fatalf("%d %s", code, body)
	}
	s.launchErr, s.pickErr = nil, errors.New("No agent runtime runs on this machine.")
	if code, _ := send(t, "POST", loop+"/v1/runs", launchBody("mbp")); code != 503 {
		t.Fatal("no runtime", code)
	}
	plain, _ := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp"), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	if code, body := send(t, "POST", plain+"/v1/runs", launchBody("mbp")); code != 503 || !strings.Contains(body, "cannot start a session") {
		t.Fatalf("%d %s", code, body)
	}
	// A launch with no root takes the root of the project.
	s.pickErr = nil
	noRoot := strings.Replace(launchBody("mbp"), `"root":"/Users/fritz/Projects/oversire-workspace",`, `"root":"",`, 1)
	if code, body := send(t, "POST", loop+"/v1/runs", noRoot); code != 409 || !strings.Contains(body, "OVERSIRE has no workspace root") {
		t.Fatalf("%d %s", code, body)
	}
	rooted, _ := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp").WithLaunch(s, s).WithRoots(func(p string) string { return "/ws/" + p }),
		server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).WithHome(homeIs{}).Routes())
	if code, _ := send(t, "POST", rooted+"/v1/runs", noRoot); code != 202 || s.launch.Repo != "/ws/OVERSIRE" {
		t.Fatalf("%d %+v", code, s.launch)
	}
	// A dry run does not launch.
	if code, body := send(t, "POST", loop+"/v1/runs", strings.TrimSuffix(launchBody("mbp"), "}")+`,"dryRun":true}`); code != 400 || !strings.Contains(body, "does not launch") {
		t.Fatalf("%d %s", code, body)
	}
}

func TestRoutesLaunchRefusesAnotherMachine(t *testing.T) {
	e := homeEngine(t)
	s := &fakeSessions{rt: "orca"}
	loop, _ := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp").WithLaunch(s, s), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).WithHome(homeIs{}).Routes())
	// The app sends the launch to the daemon of the conductor machine. Another daemon refuses it.
	if code, body := send(t, "POST", loop+"/v1/runs", launchBody("mini")); code != 409 || body != `{"error":"Send the launch to the daemon of mini."}` || s.launch != nil {
		t.Fatalf("%d %s %+v", code, body, s.launch)
	}
	// A launch does not go to home: the member daemon mbp launches on its own machine for its CLI.
	home, _ := serve(t, server.NewConductRoutes(homeEngine(t), conduct.NewStarter(homeEngine(t), "home-mac"), server.NewForward(homeIs{}, http.DefaultClient), "home-mac", nil).Routes())
	member := homeEngine(t)
	memberLoop, _ := serve(t, server.NewConductRoutes(member, conduct.NewStarter(member, "mbp").WithLaunch(s, s), server.NewForward(homeIs{base: home}, http.DefaultClient), "mbp", nil).WithHome(homeIs{}).Routes())
	if code, body := send(t, "POST", memberLoop+"/v1/runs", launchBody("mbp")); code != 202 || !strings.Contains(body, `"machine":"mbp"`) || s.launch == nil {
		t.Fatalf("%d %s", code, body)
	}
	// A start of the same member goes to home, as each other write.
	start := strings.TrimSuffix(launchBody("mbp"), `"launch":true}`) + `"tickets":[{"key":"OVERSIRE-1072","title":"Queue map order","blockers":[],"external":[],"repos":[],"kind":"subagent","state":"open"}]}`
	if code, body := send(t, "POST", memberLoop+"/v1/runs", start); code != 201 || !strings.Contains(body, `"id":"r-4a44bd"`) || len(member.List(false, "")) != 0 {
		t.Fatalf("%d %s %d", code, body, len(member.List(false, "")))
	}
}

func TestRoutesDryRunGivesThePreview(t *testing.T) {
	e := homeEngine(t)
	names := func() ([]agent.AgentView, error) {
		return []agent.AgentView{{Def: agent.AgentDef{Name: "codex-general"}}, {Def: agent.AgentDef{Name: "opencode review"}}}, nil
	}
	loop, _ := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp").WithAgents(names), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	body := strings.TrimSuffix(launchBody("mbp"), `"launch":true}`) + `"dryRun":true,"tickets":[{"key":"OVERSIRE-1072","title":"Queue map order","blockers":[],"external":[],"repos":[],"kind":"subagent","state":"open"}]}`
	code, out := send(t, "POST", loop+"/v1/runs", body)
	var p conduct.ConductPreview
	if code != 200 || json.Unmarshal([]byte(out), &p) != nil || p.Run.ID != "r-4a44bd" || p.Run.State != conduct.ConductRunning || p.Allowed != 4 || p.Account != "opencode:glm" ||
		len(p.Problems) != 0 || len(p.Lines) != 7 || len(p.Agents) != 0 || len(e.List(false, "")) != 0 {
		t.Fatalf("%d %s", code, out)
	}
	// Session workers name the agents of the daemon; a bad body gives its problems, not an error.
	code, out = send(t, "POST", loop+"/v1/runs", strings.Replace(strings.Replace(body, `"workers":"subagent"`, `"workers":"session"`, 1), `"slots":4`, `"slots":9`, 1))
	if code != 200 || json.Unmarshal([]byte(out), &p) != nil || !reflect.DeepEqual(p.Agents, []string{"codex-general", "opencode review"}) ||
		!reflect.DeepEqual(p.Problems, []string{"slots must be 1 to 8."}) || !strings.Contains(p.Lines[len(p.Lines)-1], "slots must be 1 to 8.") {
		t.Fatalf("%d %s", code, out)
	}
	// The start itself answers 201 with the run; the engine's refusals keep their status.
	code, out = send(t, "POST", loop+"/v1/runs", strings.Replace(body, `"dryRun":true,`, "", 1))
	var r conduct.ConductRun
	if code != 201 || json.Unmarshal([]byte(out), &r) != nil || r.ID != "r-4a44bd" || len(r.Tickets) != 1 || strings.Contains(out, `"forecast"`) {
		t.Fatalf("%d %s", code, out)
	}
	if code, body := send(t, "POST", loop+"/v1/runs", strings.Replace(body, `"dryRun":true,`, "", 1)); code != 409 || !strings.Contains(body, "is open for this scope") {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := send(t, "POST", loop+"/v1/runs", `{"scope":`); code != 400 {
		t.Fatalf("%d %s", code, body)
	}
	// next claims the ticket, with or without a body; the patch binds the worker.
	code, out = send(t, "POST", loop+"/v1/runs/r-4a44bd/next", "")
	var next conduct.ConductNext
	if code != 200 || json.Unmarshal([]byte(out), &next) != nil || len(next.Start) != 1 || next.Start[0].Key != "OVERSIRE-1072" || next.Start[0].Group == "" || next.Allowed != 4 {
		t.Fatalf("%d %s", code, out)
	}
	code, out = send(t, "PATCH", loop+"/v1/runs/r-4a44bd/workers/OVERSIRE-1072", `{"state":"working","subagent":"child-1"}`, "Authorization", "Bearer x", app.AgentHeader, "claude/s1")
	if code != 200 || json.Unmarshal([]byte(out), &r) != nil || r.Tickets[0].State != conduct.WorkerWorking || r.Tickets[0].Subagent != "child-1" {
		t.Fatalf("%d %s", code, out)
	}
	if code, body := send(t, "PATCH", loop+"/v1/runs/r-4a44bd/workers/OVERSIRE-1072", `{"state":"open"}`); code != 409 || !strings.Contains(body, "cannot become open") {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := send(t, "PATCH", loop+"/v1/runs/r-4a44bd/workers/OVERSIRE-9", `{}`); code != 404 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := send(t, "POST", loop+"/v1/runs/r-nope/next", "{}"); code != 404 {
		t.Fatalf("%d %s", code, body)
	}
}

func TestRoutesGetAndList(t *testing.T) {
	e := homeEngine(t, run("r-a", conduct.ConductRunning, t0), run("r-b", conduct.ConductDone, t2))
	loop, _ := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp"), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	var list []conduct.ConductRun
	for _, c := range []struct{ query, ids string }{
		{"", "r-b r-a"}, {"?open=1", "r-a"}, {"?worker=OVERSIRE-1068", "r-b r-a"}, {"?open=1&worker=OVERSIRE-1068", "r-a"}, {"?worker=OVERSIRE-9", ""},
	} {
		code, body := send(t, "GET", loop+"/v1/runs"+c.query, "")
		if code != 200 || json.Unmarshal([]byte(body), &list) != nil || list == nil || ids(list) != c.ids {
			t.Errorf("%s: %d %s", c.query, code, body)
		}
	}
	if code, body := send(t, "GET", loop+"/v1/runs/r-a", ""); code != 200 || !strings.Contains(body, `"id":"r-a"`) || !strings.Contains(body, `"state":"running"`) {
		t.Fatal(code, body)
	}
	if code, body := send(t, "GET", loop+"/v1/runs/r-nope", ""); code != 404 || body != `{"error":"There is no run r-nope."}` {
		t.Fatal(code, body)
	}
}

func TestRoutesRefuseADaemonWrite(t *testing.T) {
	e := homeEngine(t, run("r-a", conduct.ConductRunning, t0))
	loop, tailnet := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp"), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	const no = `{"error":"Only an app or the CLI changes a run."}`
	for _, verb := range []string{"pause", "resume", "stop"} {
		if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/"+verb, "", "Authorization", "Bearer peer"); code != 403 || body != no {
			t.Errorf("daemon %s: %d %s", verb, code, body)
		}
	}
	if code, _ := send(t, "POST", tailnet+"/v1/runs/r-a/pause", ""); code != 401 {
		t.Fatal("no credential", code)
	}
	if code, body := send(t, "GET", tailnet+"/v1/runs/r-a", "", "Authorization", "Bearer peer"); code != 200 {
		t.Fatal("a daemon reads", code, body)
	}
	// The call of the CLI of mini that its daemon forwards passes. The agent header names the actor.
	fwd := []string{"Authorization", "Bearer tok", server.ForwardedHeader, "1", server.ViaHeader, "cli@mini", app.AgentHeader, "claude/s1"}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/pause", "", fwd...); code != 200 || !strings.Contains(body, `"reason":"Paused by claude/s1."`) {
		t.Fatal("a forwarded CLI call", code, body)
	}
	r, _ := e.Get("r-a")
	if last := r.Log[len(r.Log)-1]; last.Kind != "conduct.paused" || last.Actor != "claude/s1" || last.ActorType != event.ActorAgent {
		t.Fatalf("%+v", last)
	}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/pause", "", "Authorization", "Bearer good"); code != 409 || !strings.Contains(body, "Only a running run can pause") {
		t.Fatal("the app gets the refusal of the engine", code, body)
	}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-a/resume", "", "Authorization", "Bearer good"); code != 200 || !strings.Contains(body, `"state":"running"`) {
		t.Fatal("an app changes a run", code, body)
	}
	if code, body := send(t, "POST", tailnet+"/v1/runs/r-nope/stop", "", "Authorization", "Bearer good"); code != 404 {
		t.Fatal(code, body)
	}

	// The CLI on a member goes through the daemon of the member to home.
	member := homeEngine(t)
	memberLoop, _ := serve(t, server.NewConductRoutes(member, conduct.NewStarter(member, "mini"), server.NewForward(homeIs{base: loop}, http.DefaultClient), "mini", nil).Routes())
	if code, body := send(t, "GET", memberLoop+"/v1/runs", ""); code != 200 || !strings.Contains(body, `"id":"r-a"`) {
		t.Fatal("a member forwards a read", code, body)
	}
	if code, body := send(t, "POST", memberLoop+"/v1/runs/r-a/stop", ""); code != 200 || !strings.Contains(body, `"state":"stopped"`) {
		t.Fatal("a member forwards a write", code, body)
	}
	if r, _ := e.Get("r-a"); r.State != conduct.ConductStopped || len(member.List(false, "")) != 0 {
		t.Fatalf("home %s, member runs %d", r.State, len(member.List(false, "")))
	}
}

// usageStore is the usage store on a temporary folder.
func usageStore(t *testing.T) *usage.Store {
	t.Helper()
	ctx, dir := context.Background(), t.TempDir()
	file := func(name string) *store.DB {
		db, err := store.Open(ctx, filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	core := file("core.db")
	log, err := event.New(ctx, core)
	if err != nil {
		t.Fatal(err)
	}
	s, err := usage.NewStore(ctx, core, file("telemetry.db"), log, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// tokenRow is a usage row of a harness session, with input tokens only.
func tokenRow(id, session, sub string, at time.Time, input int64) usage.TokenUsage {
	return usage.TokenUsage{ID: "claude:" + id, At: at, Machine: "mbp", Harness: "claude", Model: "m", Session: session, Subagent: sub,
		Tokens: usage.TokenCounts{Input: input}}
}

func TestGetFillsTheTokens(t *testing.T) {
	st := usageStore(t)
	r := run("r-a", conduct.ConductRunning, t0)
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
	r.Tickets = []conduct.ConductWorker{
		{Key: "OVERSIRE-1068", Kind: conduct.ConductSubagent, State: conduct.WorkerWorking, Subagent: "a1b2", Started: &t1},
		{Key: "OVERSIRE-1091", Kind: conduct.ConductSubagent, State: conduct.WorkerWorking, Subagent: "ses_child", Started: &t2},
		{Key: "OVERSIRE-1098", Kind: conduct.ConductSession, State: conduct.WorkerWorking, Session: "w-root", Started: &t1},
		{Key: "OVERSIRE-1082", Kind: conduct.ConductSubagent, State: conduct.WorkerOpen},
	}
	// The conductor session is ses_1. The rows of a child carry the root session in session and the child id in subagent.
	// The rows before a start, and the rows of another session, are out of scope.
	if _, err := st.AppendUsage(context.Background(), []usage.TokenUsage{
		tokenRow("main", "ses_1", "", t0.Add(10*time.Minute), 1000), tokenRow("main-before", "ses_1", "", t0.Add(-time.Hour), 7),
		tokenRow("child-a1b2", "ses_1", "a1b2", t1.Add(time.Minute), 100), tokenRow("child-a1b2-before", "ses_1", "a1b2", t1.Add(-time.Minute), 5),
		tokenRow("child-ses", "ses_1", "ses_child", t2.Add(time.Minute), 200),
		tokenRow("root-main", "w-root", "", t1.Add(time.Minute), 300), tokenRow("root-sub", "w-root", "sub1", t1.Add(time.Minute), 30),
		tokenRow("other", "ses_9", "", t0.Add(time.Hour), 9999),
	}); err != nil {
		t.Fatal(err)
	}
	// r-b has a started worker that used no tokens. It is newer, so the list has it first.
	quiet := run("r-b", conduct.ConductRunning, t1)
	quiet.Tickets[0].State, quiet.Tickets[0].Subagent = conduct.WorkerWorking, "a9"
	e := homeEngine(t, r, quiet)
	loop, _ := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp"), server.NewForward(homeIs{}, http.DefaultClient), "mbp", st.UsageSum).Routes())
	var one conduct.ConductRun
	var list []conduct.ConductRun
	if code, body := send(t, "GET", loop+"/v1/runs/r-a", ""); code != 200 || json.Unmarshal([]byte(body), &one) != nil {
		t.Fatal(code, body)
	}
	if code, body := send(t, "GET", loop+"/v1/runs", ""); code != 200 || json.Unmarshal([]byte(body), &list) != nil || ids(list) != "r-b r-a" {
		t.Fatal(code, body)
	}
	// The run counts the conductor and the three workers: 1000 + 100 + 200 + 300 + 30. The read fills the get and the list.
	want := map[string]int64{"OVERSIRE-1068": 100, "OVERSIRE-1091": 200, "OVERSIRE-1098": 330}
	for _, got := range []conduct.ConductRun{one, list[1]} {
		if got.Tokens == nil || got.Tokens.Input != 1630 || got.Tokens.Output != 0 {
			t.Errorf("tokens of the run %+v", got.Tokens)
		}
		for _, w := range got.Tickets {
			if n, started := want[w.Key]; started {
				if w.Tokens == nil || w.Tokens.Input != n {
					t.Errorf("%s: tokens %+v, want input %d", w.Key, w.Tokens, n)
				}
			} else if w.Tokens != nil {
				t.Errorf("%s is not started and has tokens %+v", w.Key, w.Tokens)
			}
		}
	}
	if list[0].Tokens != nil || list[0].Tickets[0].Tokens != nil {
		t.Errorf("a run with no usage rows has tokens %+v %+v", list[0].Tokens, list[0].Tickets[0].Tokens)
	}
	// The read fills a copy: the engine keeps no tokens.
	if kept, _ := e.Get("r-a"); kept.Tokens != nil || kept.Tickets[0].Tokens != nil {
		t.Errorf("the engine keeps tokens %+v", kept.Tokens)
	}
}

func TestGetWithNoTokenReaderFillsNothing(t *testing.T) {
	e := homeEngine(t, run("r-a", conduct.ConductRunning, t0))
	loop, _ := serve(t, server.NewConductRoutes(e, conduct.NewStarter(e, "mbp"), server.NewForward(homeIs{}, http.DefaultClient), "mbp", nil).Routes())
	for _, path := range []string{"/v1/runs/r-a", "/v1/runs"} {
		if code, body := send(t, "GET", loop+path, ""); code != 200 || strings.Contains(body, `"tokens"`) {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
}
