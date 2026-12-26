package server_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

type fakeOwner struct{ owns bool }

const hint = "Run oversire group take-state."

func (o *fakeOwner) Owns() bool   { return o.owns }
func (o *fakeOwner) Hint() string { return hint }

// fakeGroup is the group of mbp with an other machine as home. An empty base: there is no route to home.
type fakeGroup struct{ home, base string }

func (g fakeGroup) MirrorHome() (string, string, bool) {
	if g.base == "" {
		return "", "", true
	}
	return g.base, "tok", false
}
func (g fakeGroup) Info() (string, string)  { return "g", g.home }
func (g fakeGroup) Self() fleet.GroupMember { return fleet.GroupMember{Machine: "mbp"} }

// actionHome is the transport to the home daemon of a test. It records each request.
type actionHome struct {
	answer func(*http.Request) (*http.Response, error) // nil: the action is ok
	sent   []string
}

func (h *actionHome) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	h.sent = append(h.sent, strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Authorization"),
		r.Header.Get(server.ForwardedHeader), r.Header.Get(server.ViaHeader), r.Header.Get(server.AgentHeader), string(body)}, "|"))
	if h.answer != nil {
		return h.answer(r)
	}
	return reply(200, `{"id":"a-home","status":"ok","summary":"from home."}`)(r)
}

func (h *actionHome) forward(home, base string) *server.ActionForward {
	return server.NewActionForward(fakeGroup{home, base}, &http.Client{Transport: h})
}

func reply(code int, body string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: code, Status: strconv.Itoa(code) + " " + http.StatusText(code), Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

func dialError(err error) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) { return nil, &net.OpError{Op: "dial", Err: err} }
}

func hold(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestBook(t *testing.T) {
	var (
		cli       = event.Actor{Type: event.ActorHuman, Via: "cli", Machine: "mbp"}
		agent     = event.Actor{Type: event.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
		paired    = event.Actor{Type: event.ActorHuman, Via: "cli@mba", Machine: "mba"}
		loop      = server.Caller{Loopback: true}
		mbaCLI    = server.Caller{Kind: string(fleet.DeviceCLI), Machine: "mba", DeviceID: "D1"}
		member    = server.Caller{Kind: string(fleet.DeviceDaemon), Machine: "mba", DeviceID: "D2"}
		agentNo   = "An agent cannot run t.human. Ask the user to run it."
		hostNo    = "t.host runs only from a CLI on mbp."
		owned     = fakeOwner{owns: true}
		big       = `{"do":"","blob":"` + strings.Repeat("A", 14<<20) + `"}`
		late      = " did not answer in time. The change can be made already. Check it before you try again, for example with: "
		notFailed = "Plane answered 503."
		noRoute   = "mbp cannot reach mini (home)."
		offline   = "mini (home) is offline."
		toHome    = "POST|/v1/actions/t.run|application/json|Bearer tok|1|cli@mbp|"
	)
	for _, tc := range []struct {
		name   string
		id     string // default t.run
		do     string // what the method does
		args   string
		agent  string
		caller server.Caller // default loopback
		owner  *fakeOwner    // default owned
		home   string        // the home machine; empty: mbp, this one
		base   string        // of home; "none": no route
		answer func(*http.Request) (*http.Response, error)
		noHome string

		code   int // of the route
		status app.AppCallStatus
		text   string
		who    event.Actor // of the method; zero: it did not run
		sent   string      // the request to home
	}{
		{name: "route", code: 200, status: "ok", text: "done.", who: cli},
		{name: "agent", agent: "claude s1", code: 200, status: "ok", text: "done.", who: agent},
		{name: "failed", do: "fail", code: 200, status: "failed", text: notFailed, who: cli},
		{name: "refused by the method", do: "refuse", code: 200, status: "notAllowed", text: "No right.", who: cli},
		{name: "args that do not decode", args: `{"do":1}`, code: 200, status: "notAllowed", text: "The args of the call are not valid.", who: cli},
		{name: "too slow", do: "wait", code: 504, text: "The daemon" + late + "oversire item list.", who: cli},
		{name: "large body", args: big, code: 200, status: "ok", text: "done.", who: cli},
		{name: "human only", id: "t.human", agent: "claude s1", code: 200, status: "notAllowed", text: agentNo},
		{name: "app only", id: "t.app", code: 200, status: "notAllowed", text: "t.app does not run from the CLI (a page)."},
		{name: "unknown id", id: "t.none", code: 404, text: "no such action"},
		{name: "paired CLI", caller: mbaCLI, code: 200, status: "ok", text: "done.", who: paired},
		{name: "host only from a paired CLI", id: "t.host", caller: mbaCLI, code: 200, status: "notAllowed", text: hostNo},
		{name: "host only", id: "t.host", code: 200, status: "ok", text: "done.", who: cli},
		{name: "no state", owner: &fakeOwner{}, code: 503, text: hint},
		{name: "a Windows home", noHome: fleet.NoWindowsHome, code: 200, status: "notAllowed", text: fleet.NoWindowsHome},

		{name: "not home", home: "mini", code: 200, status: "ok", text: "from home.", sent: toHome + `|{"args":{"do":"","note":"s3cret"}}`},
		{name: "not home, agent", home: "mini", agent: "claude s1", code: 200, status: "ok", text: "from home.",
			sent: toHome + `claude s1|{"args":{"do":"","note":"s3cret"},"agent":"claude s1"}`},
		{name: "a Windows worker", noHome: fleet.NoWindowsHome, home: "mini", args: "{}", code: 200, status: "ok", text: "from home.", sent: toHome + `|{"args":{}}`},
		{name: "not home, host only", id: "t.host", home: "mini", code: 409, text: "t.host runs only from a CLI on mini."},
		{name: "forwarded to a machine that is not home", home: "mini", caller: member, code: 409, text: "This machine is not home."},
		{name: "not home, paired CLI", home: "mini", caller: mbaCLI, code: 409, text: "This machine is not home."},
		{name: "old home", home: "mini", args: "{}", answer: reply(404, "404 page not found"), code: 503, text: "Update oversire on mini.", sent: toHome},
		{name: "home refuses", home: "mini", args: "{}", answer: reply(503, `{"error":"Open it."}`), code: 503, text: "mini (home): Open it.", sent: toHome},
		{name: "home refuses the token", home: "mini", args: "{}", answer: reply(401, ""), code: 502, text: noRoute, sent: toHome},
		{name: "a new field of home", home: "mini", args: "{}", answer: reply(200, `{"id":"a-1","status":"ok","summary":"new.","more":1}`),
			code: 200, status: "ok", text: "new.", sent: toHome},
		{name: "bad answer of home", home: "mini", args: "{}", answer: reply(200, `{"id":"","status":"ok"}`), code: 502,
			text: "mini (home) sent an answer that is not valid.", sent: toHome},
		{name: "no token for home", home: "mini", base: "none", code: 502, text: noRoute},
		{name: "no network to home", home: "mini", args: "{}", answer: dialError(syscall.EHOSTUNREACH), code: 502, text: noRoute, sent: toHome},
		{name: "home offline", home: "mini", args: "{}", answer: dialError(syscall.ECONNREFUSED), code: 503, text: offline, sent: toHome},
		{name: "home too slow", id: "item.create", home: "mini", args: `{"project":"SLING","title":"Fix x"}`, answer: hold, code: 504,
			text: "mini (home)" + late + `oversire item list --project SLING --text "Fix x".`, sent: "POST|/v1/actions/item.create|"},
		{name: "home too slow to read", id: "t.read", home: "mini", args: "{}", answer: hold, code: 504,
			text: "mini (home) did not answer in time. Try again.", sent: "POST|/v1/actions/t.read|"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := &bytes.Buffer{}
				owner, home := owned, &actionHome{answer: tc.answer}
				if tc.owner != nil {
					owner = *tc.owner
				}
				o := server.ActionOptions{Keeper: &owner, NoHome: tc.noHome, Machine: "mbp",
					Log: slog.New(slog.NewTextHandler(logs, nil))}
				if tc.home != "" {
					base := "http://" + tc.home + ":7690"
					if tc.base == "none" {
						base = ""
					}
					o.Home = home.forward(tc.home, base)
				}
				b := server.NewActionBook(o)
				var who event.Actor
				run := func(ctx context.Context, c server.Call) (server.Answer, error) {
					who = c.Who
					var in struct{ Do string }
					if err := c.Decode(&in); err != nil {
						return server.Answer{}, err
					}
					switch in.Do {
					case "fail":
						return server.Answer{}, errors.New(notFailed)
					case "refuse":
						return server.Answer{}, server.NotAllowed("No %s.", "right")
					case "wait":
						<-ctx.Done()
						return server.Answer{}, ctx.Err()
					}
					return server.Answer{Summary: "done."}, nil
				}
				for _, s := range []server.Action{{ID: "t.run"}, {ID: "t.read", Kind: server.ActionRead}, {ID: "item.create"}, {ID: "t.human", HumanOnly: true},
					{ID: "t.host", HostOnly: true}, {ID: "t.app", AppOnly: "a page"}} {
					s.Title, s.Help, s.Command, s.Run = "Test", "Tests.", "item status", run
					s.Kind = cmp.Or(s.Kind, server.ActionChange)
					b.Add(s)
				}
				args := cmp.Or(tc.args, `{"do":"`+tc.do+`","note":"s3cret"}`)
				id := cmp.Or(tc.id, "t.run")

				body, _ := json.Marshal(app.ActionRequest{Args: json.RawMessage(args), Agent: tc.agent})
				req := httptest.NewRequest(http.MethodPost, "/v1/actions/"+id, bytes.NewReader(body))
				if tc.caller == member {
					req.Header.Set(server.ForwardedHeader, "1")
					req.Header.Set(server.ViaHeader, "cli@mba")
				}
				if tc.caller == (server.Caller{}) {
					tc.caller = loop
				}
				rec := serve(b, req, tc.caller)
				var out struct {
					app.AppCallResult
					Error string `json:"error"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &out)
				code, res, text := rec.Code, out.AppCallResult, out.Error
				if text == "" {
					text = res.Summary
				}
				if code != tc.code || res.Status != tc.status || !strings.HasPrefix(text, tc.text) ||
					tc.text == "" && text != "" || who != tc.who {
					t.Errorf("code %d, status %q, text %q, who %+v", code, res.Status, text, who)
				}
				if sent := strings.Join(home.sent, "\n"); !strings.HasPrefix(sent, tc.sent) || tc.sent == "" && sent != "" {
					t.Errorf("to home: %s", sent)
				}
				if strings.Contains(logs.String()+text, "s3cret") {
					t.Error("an arg in the log or in a text: " + logs.String())
				}
			})
		})
	}
}

// serve gives the answer of the routes of b to the request of caller.
func serve(b *server.ActionBook, req *http.Request, caller server.Caller) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	for _, r := range b.Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(server.WithCaller(req.Context(), caller)))
	return rec
}

// The routes that an older app and an older oversire call.
func TestOldRoutes(t *testing.T) {
	const old = `{"error":"This oversire is older than the daemon. Run: oversire update"}`
	for _, tc := range []struct {
		name, method, path string
		want               string
	}{
		{"the click of an old app", "POST", "/v1/member-calls", `{"error":"Update OverSire on this Mac."}`},
		{"old app call", "POST", "/v1/app-calls", old},
		{"old auto-open", "PUT", "/v1/app/settings", old},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(server.NewActionBook(server.ActionOptions{Machine: "mbp"}), httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`)), server.Caller{Loopback: true})
			if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != tc.want {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestAdd(t *testing.T) {
	good := server.Action{ID: "t.run", Title: "Test", Help: "Tests.", Kind: server.ActionRead, Command: "item show",
		Run: func(context.Context, server.Call) (server.Answer, error) { return server.Answer{}, nil }}
	arg := server.ActionArg{Name: "key", Type: server.ArgString, Help: "The key."}
	for _, tc := range []struct {
		name string
		edit func(*server.Action)
	}{
		{"a double id", func(s *server.Action) { s.ID = "t.first" }},
		{"no title", func(s *server.Action) { s.Title = "" }},
		{"no help", func(s *server.Action) { s.Help = "" }},
		{"no kind", func(s *server.Action) { s.Kind = "" }},
		{"no method", func(s *server.Action) { s.Run = nil }},
		{"no command", func(s *server.Action) { s.Command = "" }},
		{"an arg with no help", func(s *server.Action) { s.Args = []server.ActionArg{{Name: "key", Type: server.ArgString}} }},
		{"a double arg", func(s *server.Action) { s.Args = []server.ActionArg{arg, arg} }},
		{"fields on a string", func(s *server.Action) {
			s.Args = []server.ActionArg{{Name: "key", Type: server.ArgString, Help: "h", Fields: []server.ActionArg{arg}}}
		}},
		{"a secret for an agent", func(s *server.Action) {
			s.Args = []server.ActionArg{{Name: "key", Type: server.ArgString, Help: "h", Secret: true}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := server.NewActionBook(server.ActionOptions{})
			first := good
			first.ID = "t.first"
			b.Add(first)
			s := good
			tc.edit(&s)
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			b.Add(s)
		})
	}
}

func TestGetRunsOnlyReads(t *testing.T) {
	var runs []string
	run := func(_ context.Context, c server.Call) (server.Answer, error) {
		runs = append(runs, string(c.Args))
		return server.Answer{Summary: "read.", Data: c.Who.Via}, nil
	}
	b := server.NewActionBook(server.ActionOptions{Machine: "mbp"})
	b.Add(server.Action{ID: "t.read", Title: "Read", Help: "Reads.", Kind: server.ActionRead, Command: "t read", Run: run},
		server.Action{ID: "t.change", Title: "Change", Help: "Changes.", Kind: server.ActionChange, Command: "t change", Run: run})
	mux := http.NewServeMux()
	for _, r := range b.Routes() {
		mux.Handle(r.Pattern, r.Handle)
	}
	call := func(method, path, body string, caller server.Caller) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(server.WithCaller(req.Context(), caller))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var res app.AppCallResult
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
				t.Fatal(err)
			}
			return w.Code, res.Summary + " " + string(res.Data)
		}
		return w.Code, w.Body.String()
	}
	browser := server.Caller{DeviceID: "W1", Name: "Safari on iPhone", Kind: string(fleet.DeviceWeb), Machine: "browser", Access: fleet.WebAnswer}
	args := "/v1/actions/t.read?args=" + url.QueryEscape(`{"key":"A-1"}`)
	for _, tc := range []struct {
		name, method, path, body string
		caller                   server.Caller
		code                     int
		ran                      string // the args of the method; "-": it did not run
	}{
		{"post", "POST", "/v1/actions/t.read", `{"args":{"key":"A-1"}}`, browser, 200, `{"key":"A-1"}`},
		{"get", "GET", args, "", browser, 200, `{"key":"A-1"}`},
		{"get with no args", "GET", "/v1/actions/t.read", "", browser, 200, ""},
		{"get from loopback", "GET", "/v1/actions/t.read", "", server.Caller{Loopback: true}, 200, ""},
		{"get of a change", "GET", "/v1/actions/t.change", "", server.Caller{Loopback: true}, 405, "-"},
		{"bad args", "GET", "/v1/actions/t.read?args=%7B", "", browser, 400, "-"},
		{"unknown id", "GET", "/v1/actions/t.none", "", browser, 404, "-"},
		{"an app", "GET", "/v1/actions/t.read", "", server.Caller{DeviceID: "D1", Kind: string(fleet.DeviceApp), Machine: "mba"}, 404, "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs = nil
			code, body := call(tc.method, tc.path, tc.body, tc.caller)
			if code != tc.code {
				t.Fatalf("%d %s", code, body)
			}
			if tc.ran == "-" {
				if len(runs) != 0 {
					t.Errorf("it ran: %v", runs)
				}
				return
			}
			if len(runs) != 1 || runs[0] != tc.ran {
				t.Errorf("args %q", runs)
			}
		})
	}
	// A GET gives the answer of the POST.
	_, post := call("POST", "/v1/actions/t.read", `{}`, browser)
	if _, get := call("GET", "/v1/actions/t.read", "", browser); get != post {
		t.Errorf("GET %q, POST %q", get, post)
	}
}

// The request unit stands for the line of the access log.
func TestAnActionWritesOneLine(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	b := server.NewActionBook(server.ActionOptions{Machine: "mbp", Log: log})
	b.Add(server.Action{ID: "t.run", Title: "Run", Help: "Runs.", Kind: server.ActionChange, Command: "t run",
		Run: func(context.Context, server.Call) (server.Answer, error) { return server.Answer{}, nil }})
	start := func(kind, name string) (context.Context, *obs.Work) {
		logs.Reset()
		return obs.Unit(obs.WithLogger(context.Background(), log), kind, name)
	}
	lines := func(want ...string) {
		t.Helper()
		got := strings.Split(strings.TrimSpace(logs.String()), "\n")
		if !slices.EqualFunc(got, want, strings.Contains) {
			t.Errorf("lines %q, want %q", got, want)
		}
	}

	ctx, request := start("request", "POST /v1/actions/t.run")
	serve(b, httptest.NewRequest(http.MethodPost, "/v1/actions/t.run", strings.NewReader(`{}`)).WithContext(ctx), server.Caller{Loopback: true})
	request.End(nil)
	lines("msg=op name=t.run")
	for _, want := range []string{"actor=human", "status=ok"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no %q in %q", want, logs.String())
		}
	}

	ctx, job := start("job", "sweep")
	if _, err := b.Run(ctx, "t.run", server.Call{}); err != nil {
		t.Fatal(err)
	}
	job.End(nil)
	lines("msg=op name=t.run", "msg=job name=sweep")
}
