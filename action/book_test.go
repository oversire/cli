package action

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

type fakeOwner struct {
	owns, holds bool
	opens       bool // Wait ends with the daemon as the owner
}

func (o *fakeOwner) Owns() bool     { return o.owns }
func (o *fakeOwner) AppHolds() bool { return o.holds }
func (o *fakeOwner) Wait(ctx context.Context) error {
	if o.opens {
		o.owns = true
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

type fakeHome struct {
	machine string
	calls   int
}

func (h *fakeHome) Home() (string, bool) { return h.machine, true }
func (h *fakeHome) Do(context.Context, wire.AppCall) (wire.AppCallResult, error) {
	h.calls++
	return wire.AppCallResult{ID: "c-home", Status: wire.AppCallOK, Summary: "from home."}, nil
}

func TestBook(t *testing.T) {
	var (
		cli       = server.Who{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}
		agent     = server.Who{Type: wire.ActorAgent, Name: "claude s1", Via: "cli", Machine: "mbp"}
		paired    = server.Who{Type: wire.ActorHuman, Via: "cli@mba", Machine: "mba"}
		click     = server.Who{Type: wire.ActorHuman, Via: "app@mba", Machine: "mba"}
		mbaAgent  = server.Who{Type: wire.ActorAgent, Name: "codex s2", Via: "cli@mba", Machine: "mba"}
		agentNo   = "An agent cannot run t.human. Ask the user to run it."
		hostNo    = "t.host runs only from a CLI on mbp."
		owned     = fakeOwner{owns: true}
		big       = `{"do":"","blob":"` + strings.Repeat("A", 14<<20) + `"}`
		timeout   = "The daemon did not answer in time. The change can be made already."
		notGiven  = "OverSire on mbp did not give its state to the daemon yet. Try again in a minute."
		notFailed = "Plane answered 503."
	)
	for _, tc := range []struct {
		name   string
		door   string // route, app or member
		id     string
		do     string // what the method does
		args   string
		agent  string
		from   string // the machine of a paired CLI or of a click
		cli    bool   // the member call has a command
		owner  fakeOwner
		noApp  bool
		home   string // the home machine; empty: mbp, this one
		noHome string

		code    int // of the route
		handled bool
		status  wire.AppCallStatus
		text    string
		who     server.Who // of the method; zero: it did not run
		err     error
		sent    int // calls to home
	}{
		{name: "route", door: "route", id: "t.run", owner: owned, code: 200, status: "ok", text: "done.", who: cli},
		{name: "route, agent", door: "route", id: "t.run", agent: "claude s1", owner: owned, code: 200, status: "ok", text: "done.", who: agent},
		{name: "route, failed", door: "route", id: "t.run", do: "fail", owner: owned, code: 200, status: "failed", text: notFailed, who: cli},
		{name: "route, refused by the method", door: "route", id: "t.run", do: "refuse", owner: owned, code: 200, status: "notAllowed", text: "No right.", who: cli},
		{name: "route, args that do not decode", door: "route", id: "t.run", args: `{"do":1}`, owner: owned, code: 200, status: "notAllowed", text: "The args of the call are not valid.", who: cli},
		{name: "route, too slow", door: "route", id: "t.run", do: "wait", owner: owned, code: 504, text: timeout, who: cli},
		{name: "route, large body", door: "route", id: "t.run", args: big, owner: owned, code: 200, status: "ok", text: "done.", who: cli},
		{name: "route, human only", door: "route", id: "t.human", agent: "claude s1", owner: owned, code: 200, status: "notAllowed", text: agentNo},
		{name: "route, app only", door: "route", id: "t.app", owner: owned, code: 200, status: "notAllowed", text: "The app does not run t.app from the CLI."},
		{name: "route, unknown id", door: "route", id: "t.none", owner: owned, code: 404, text: "no such action"},
		{name: "route, not the owner", door: "route", id: "t.run", code: 404, text: "no such action"},

		{name: "app call", door: "app", id: "t.run", owner: owned, handled: true, status: "ok", text: "done.", who: cli},
		{name: "app call, paired CLI", door: "app", id: "t.run", from: "mba", owner: owned, handled: true, status: "ok", text: "done.", who: paired},
		{name: "app call, host only from a paired CLI", door: "app", id: "t.host", from: "mba", owner: owned, handled: true, status: "notAllowed", text: hostNo},
		{name: "app call, host only", door: "app", id: "t.host", owner: owned, handled: true, status: "ok", text: "done.", who: cli},
		{name: "app call, too slow", door: "app", id: "t.run", do: "wait", owner: owned, handled: true, who: cli, err: context.DeadlineExceeded},
		{name: "app call, unknown id", door: "app", id: "t.none", owner: owned},
		{name: "app call, an app holds the lease", door: "app", id: "t.run", owner: fakeOwner{holds: true}},
		{name: "app call, no app", door: "app", id: "t.run", noApp: true},
		{name: "app call, the new app gives its state", door: "app", id: "t.run", owner: fakeOwner{opens: true}, handled: true, status: "ok", text: "done.", who: cli},
		{name: "app call, the app gives no state", door: "app", id: "t.run", handled: true, status: "failed", text: notGiven},
		{name: "app call, not home", door: "app", id: "t.run", home: "mini", handled: true, status: "ok", text: "from home.", sent: 1},
		{name: "app call, not home, with a client", door: "app", id: "t.run", home: "mini", from: "mba", handled: true, err: ErrNotHome},
		{name: "app call, not home, host only", door: "app", id: "t.host", home: "mini", handled: true, status: "notAllowed", text: "t.host runs only from a CLI on mini."},

		{name: "app call, a Windows home", door: "app", id: "t.run", noHome: wire.NoWindowsHome, handled: true, status: "notAllowed", text: wire.NoWindowsHome},
		{name: "app call, a Windows home, unknown id", door: "app", id: "t.none", noHome: wire.NoWindowsHome, handled: true, status: "notAllowed", text: wire.NoWindowsHome},
		{name: "app call, a Windows worker", door: "app", id: "t.run", noHome: wire.NoWindowsHome, home: "mini", handled: true, status: "ok", text: "from home.", sent: 1},

		{name: "click", door: "member", id: "t.run", from: "mba", owner: owned, handled: true, status: "ok", text: "done.", who: click},
		{name: "click, app only", door: "member", id: "t.app", from: "mba", owner: owned, handled: true, status: "ok", text: "done.", who: click},
		{name: "member command, agent", door: "member", id: "t.run", from: "mba", cli: true, agent: "codex s2", owner: owned, handled: true, status: "ok", text: "done.", who: mbaAgent},
		{name: "member command, app only", door: "member", id: "t.app", from: "mba", cli: true, owner: owned, handled: true, status: "notAllowed", text: "The app does not run t.app from the CLI."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				logs := &bytes.Buffer{}
				owner, home := tc.owner, &fakeHome{machine: "mbp"}
				if tc.home != "" {
					home.machine = tc.home
				}
				b := NewBook(Options{Keeper: &owner, Home: home, AppHere: func() bool { return !tc.noApp }, NoHome: tc.noHome, Machine: "mbp",
					Log: slog.New(slog.NewTextHandler(logs, nil))})
				var who server.Who
				run := func(ctx context.Context, c Call) (Answer, error) {
					who = c.Who
					var in struct{ Do string }
					if err := c.Decode(&in); err != nil {
						return Answer{}, err
					}
					switch in.Do {
					case "fail":
						return Answer{}, errors.New(notFailed)
					case "refuse":
						return Answer{}, NotAllowed("No %s.", "right")
					case "wait":
						<-ctx.Done()
						return Answer{}, ctx.Err()
					}
					return Answer{Summary: "done."}, nil
				}
				spec := Spec{Title: "Test", Help: "Tests.", Kind: Change, Command: "item status", Run: run}
				for _, s := range []Spec{{ID: "t.run"}, {ID: "t.human", HumanOnly: true}, {ID: "t.host", HostOnly: true}, {ID: "t.app", AppOnly: "a page"}} {
					x := spec
					x.ID, x.HumanOnly, x.HostOnly, x.AppOnly = s.ID, s.HumanOnly, s.HostOnly, s.AppOnly
					b.Add(x)
				}
				args := tc.args
				if args == "" {
					args = `{"do":"` + tc.do + `","note":"s3cret"}`
				}

				var res wire.AppCallResult
				var handled bool
				var err error
				code, text := 0, ""
				switch tc.door {
				case "route":
					body, _ := json.Marshal(wire.ActionRequest{Args: json.RawMessage(args), Agent: tc.agent})
					req := httptest.NewRequest(http.MethodPost, "/v1/actions/"+tc.id, bytes.NewReader(body))
					rec := httptest.NewRecorder()
					mux := http.NewServeMux()
					for _, r := range b.Routes() {
						mux.HandleFunc(r.Pattern, r.Handle)
					}
					mux.ServeHTTP(rec, req.WithContext(server.WithCaller(req.Context(), server.Caller{Loopback: true})))
					code = rec.Code
					var out struct {
						wire.AppCallResult
						Error string `json:"error"`
					}
					_ = json.Unmarshal(rec.Body.Bytes(), &out)
					res, text = out.AppCallResult, out.Error
				case "app":
					c := wire.AppCall{ID: "c-1", Action: tc.id, Args: json.RawMessage(args), Agent: tc.agent}
					if tc.from != "" {
						c.Client = &wire.MemberCaller{Machine: tc.from}
					}
					res, handled, err = b.Take(t.Context(), c)
				case "member":
					c := wire.MemberCall{ID: "m-1", Action: tc.id, Args: json.RawMessage(args), From: wire.MemberCaller{Machine: tc.from}}
					if tc.cli {
						c.CLI = &wire.MemberCLI{Agent: tc.agent}
					}
					res, handled, err = b.TakeMember(t.Context(), c)
				}
				if text == "" {
					text = res.Summary
				}
				if code != tc.code || handled != tc.handled || res.Status != tc.status || !strings.HasPrefix(text, tc.text) ||
					tc.text == "" && text != "" || who != tc.who || !errors.Is(err, tc.err) || home.calls != tc.sent {
					t.Errorf("code %d, handled %v, status %q, text %q, who %+v, err %v, home %d", code, handled, res.Status, text, who, err, home.calls)
				}
				if strings.Contains(logs.String()+text, "s3cret") {
					t.Error("an arg in the log or in a text: " + logs.String())
				}
			})
		})
	}
}

func TestAdd(t *testing.T) {
	good := Spec{ID: "t.run", Title: "Test", Help: "Tests.", Kind: Read, Command: "item show",
		Run: func(context.Context, Call) (Answer, error) { return Answer{}, nil }}
	arg := Arg{Name: "key", Type: String, Help: "The key."}
	for _, tc := range []struct {
		name string
		edit func(*Spec)
	}{
		{"a double id", func(s *Spec) { s.ID = "t.first" }},
		{"no title", func(s *Spec) { s.Title = "" }},
		{"no help", func(s *Spec) { s.Help = "" }},
		{"no kind", func(s *Spec) { s.Kind = "" }},
		{"no method", func(s *Spec) { s.Run = nil }},
		{"no command", func(s *Spec) { s.Command = "" }},
		{"an arg with no help", func(s *Spec) { s.Args = []Arg{{Name: "key", Type: String}} }},
		{"a double arg", func(s *Spec) { s.Args = []Arg{arg, arg} }},
		{"fields on a string", func(s *Spec) { s.Args = []Arg{{Name: "key", Type: String, Help: "h", Fields: []Arg{arg}}} }},
		{"a secret for an agent", func(s *Spec) { s.Args = []Arg{{Name: "key", Type: String, Help: "h", Secret: true}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBook(Options{})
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
	run := func(_ context.Context, c Call) (Answer, error) {
		runs = append(runs, string(c.Args))
		return Answer{Summary: "read.", Data: c.Who.Via}, nil
	}
	b := NewBook(Options{Machine: "mbp"})
	b.Add(Spec{ID: "t.read", Title: "Read", Help: "Reads.", Kind: Read, Command: "t read", Run: run},
		Spec{ID: "t.change", Title: "Change", Help: "Changes.", Kind: Change, Command: "t change", Run: run})
	mux := http.NewServeMux()
	for _, r := range b.Routes() {
		mux.Handle(r.Pattern, r.Handle)
	}
	call := func(method, path, body string, caller server.Caller) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(server.WithCaller(req.Context(), caller))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var res wire.AppCallResult
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
				t.Fatal(err)
			}
			return w.Code, res.Summary + " " + string(res.Data)
		}
		return w.Code, w.Body.String()
	}
	browser := server.Caller{DeviceID: "W1", Name: "Safari on iPhone", Kind: string(wire.DeviceWeb), Machine: "browser", Access: wire.WebAnswer}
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
		{"an app", "GET", "/v1/actions/t.read", "", server.Caller{DeviceID: "D1", Kind: string(wire.DeviceApp), Machine: "mba"}, 404, "-"},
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
