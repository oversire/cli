package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/usagetest"
	"github.com/oversire/cli/internal/vendors"
	"github.com/oversire/cli/wire"
)

const (
	codeClient   = "AAAA-BBBB" // gives the device A
	codeReporter = "AAAACCCC"
	codeClientB  = "AAAADDDD" // gives the device B
	codeRefused  = "AAAAEEEE"
	tokenA       = "token-of-a-secret"
	tokenB       = "token-of-b-secret"
	tokenR       = "token-of-r-secret"
)

// signInCloud is the cloud Worker: the discovery, the pairing and the routes of a client.
type signInCloud struct {
	mu           sync.Mutex
	app, version string
	refused      map[string]bool
	failRegister bool
	registers    []map[string]any
	deleted      []string
	answers      []string
	requests     int
	answerStatus int
	*httptest.Server
}

func newSignInCloud(t *testing.T) *signInCloud {
	f := &signInCloud{app: "oversire-cloud", version: "5", refused: map[string]bool{}, answerStatus: http.StatusOK}
	devices := map[string][2]string{tokenA: {"A", "client"}, tokenB: {"B", "client"}, tokenR: {"R", "reporter"}}
	codes := map[string]string{"AAAABBBB": tokenA, codeReporter: tokenR, codeClientB: tokenB}
	reply := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.Method + " " + r.URL.Path {
		case "GET /":
			reply(w, map[string]string{"app": f.app, "version": f.version})
			return
		case "POST /pair":
			code, _ := body["code"].(string)
			token, ok := codes[code]
			if !ok {
				http.Error(w, "unknown code "+code, http.StatusUnauthorized)
				return
			}
			d := devices[token]
			reply(w, wire.PairResult{Token: token, DeviceID: d[0], Role: d[1], Account: "acct", HookRoute: "0123456789abcdef"})
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		d, ok := devices[token]
		if !ok || f.refused[token] {
			http.Error(w, "bad token "+token, http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/v1/whoami":
			reply(w, wire.WhoAmI{DeviceID: d[0], Role: d[1], Account: "acct", HookRoute: "0123456789abcdef"})
		case r.URL.Path == "/v1/devices/self":
			f.registers = append(f.registers, body)
			if f.failRegister {
				http.Error(w, "boom", http.StatusInternalServerError)
			}
		case r.Method == http.MethodDelete:
			f.deleted = append(f.deleted, strings.TrimPrefix(r.URL.Path, "/v1/devices/"))
		case r.URL.Path == "/v1/pairing":
			reply(w, map[string]any{"code": "RUNNER99", "expiresAt": 1})
		case strings.HasPrefix(r.URL.Path, "/v1/runner-sessions/"):
			data, _ := json.Marshal(body)
			f.answers = append(f.answers, r.URL.Path+" "+string(data))
			w.WriteHeader(f.answerStatus)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

type cloudRig struct {
	t       *testing.T
	cloud   *signInCloud
	dir     string
	db      *store.DB // of the sign-in
	account *vendors.Cloud
	vault   *secret.Keychain
	rows    *usage.Events
	acts    *webserver.ActionBook
	log     *bytes.Buffer
	home    string // the home machine; this machine is mbp
	changes int
	answers strings.Builder // each answer of an action or a route
}

func newCloudRig(t *testing.T) *cloudRig {
	t.Helper()
	r := &cloudRig{t: t, cloud: newSignInCloud(t), dir: t.TempDir(), log: &bytes.Buffer{}, home: "mbp"}
	r.vault = secret.NewKeychain(nil, "", "oversire.cloud", filepath.Join(r.dir, "cloud-secrets"),
		func(string) (string, error) { return "", exec.ErrNotFound })
	var err error
	r.rows = usagetest.Open(t, time.Now)
	_, r.db = usagetest.OpenCore(t, time.Now) // apart from the rows, so a test can close it
	log := slog.New(slog.NewTextHandler(r.log, nil))
	r.account, err = vendors.NewCloud(t.Context(), vendors.CloudOptions{
		DB: r.db, Vault: r.vault, Hub: hub.Caller{HTTP: r.cloud.Client()}, Name: "mbp", Human: "me@example.com",
		Home:   func() (bool, string) { return r.home == "mbp", r.home },
		Tracks: func() ([]string, []string) { return []string{"o/r"}, []string{"ws"} },
		Status: func() vendors.CloudLive {
			return vendors.CloudLive{State: "live", Health: json.RawMessage(`{"version":"5","events":3,"retentionHours":24,"rowsWrittenToday":6,"lastWebhookAt":1796040480000,"devices":[{"id":"A","name":"mbp","connected":true,"lag":0,"lastSeen":null}]}`)}
		},
		Rows: r.rows, Now: time.Now, Log: log,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.account.Watch(func() { r.changes++ })
	r.acts = webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: log})
	r.acts.Add(webserver.CloudActions(r.account)...)
	return r
}

// run runs an action as a command of a person on this machine.
func (r *cloudRig) run(id, args string) wire.AppCallResult {
	r.t.Helper()
	res, err := r.acts.Command(context.Background(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, id, wire.ActionRequest{Args: json.RawMessage(args)})
	return r.answered(res, err)
}

func (r *cloudRig) answered(res wire.AppCallResult, err error) wire.AppCallResult {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
	r.answers.WriteString(res.Summary + string(res.Data))
	return res
}

func (r *cloudRig) login(credential string) wire.AppCallResult {
	r.t.Helper()
	return r.run("cloud.login", `{"url":"`+r.cloud.URL+`/","credential":"`+credential+`"}`)
}

// hand gives the sign-in of the app to the route.
func (r *cloudRig) hand(hubURL, device, token string, header ...string) (int, string) {
	r.t.Helper()
	body, _ := json.Marshal(wire.CloudHandover{Hub: hubURL, Device: device, Token: token, On: true})
	req := httptest.NewRequest(http.MethodPut, "/v1/cloud/account", bytes.NewReader(body))
	if len(header) > 0 {
		req.Header.Set(app.AgentHeader, header[0])
	}
	w := httptest.NewRecorder()
	webserver.CloudRoutes(r.account)[0].Handle(w, req)
	r.answers.WriteString(w.Body.String())
	return w.Code, strings.TrimSpace(w.Body.String())
}

// state is what stays after a step: the sign-in, the tokens of the vault and the kinds of the rows.
func (r *cloudRig) state() string {
	r.t.Helper()
	signed := "none"
	if _, device, token, ok := r.account.Client(context.Background()); ok {
		signed = device + " " + token
	}
	tokens := []string{}
	for _, d := range []string{"A", "B", "R"} {
		if v, err := r.vault.Get(context.Background(), d); err == nil && v != "" {
			tokens = append(tokens, d)
		}
	}
	page, err := r.rows.Log().Records(context.Background(), event.Query{})
	if err != nil {
		r.t.Fatal(err)
	}
	kinds := []string{}
	for _, e := range page.Events {
		kinds = append(kinds, e.Kind)
	}
	return fmt.Sprintf("client=%s tokens=%v rows=%v", signed, tokens, kinds)
}

// noSecrets checks that no token and no code is in a log, a row, the database or an answer.
func (r *cloudRig) noSecrets() {
	r.t.Helper()
	page, err := r.rows.Log().Records(context.Background(), event.Query{})
	if err != nil {
		r.t.Fatal(err)
	}
	rows, _ := json.Marshal(page.Events)
	stored, _ := r.db.Docs("vendors.cloud").All(context.Background())
	all := r.log.String() + string(rows) + fmt.Sprintf("%s", stored) + r.answers.String()
	for _, secret := range []string{tokenA, tokenB, tokenR, "AAAABBBB", codeClient, codeReporter, codeClientB, codeRefused} {
		if strings.Contains(all, secret) {
			r.t.Errorf("%q is in a log, a row, the database or an answer:\n%s", secret, all)
		}
	}
}

func TestAccount(t *testing.T) {
	const nothing = "client=none tokens=[] rows=[]"
	const signedA = "client=A " + tokenA + " tokens=[A] rows=[account.changed]"
	for _, tc := range []struct {
		name  string
		setup func(r *cloudRig)
		act   func(r *cloudRig) wire.AppCallResult
		want  []string // parts of the summary
		state string
		after func(r *cloudRig)
	}{
		{name: "a code", act: func(r *cloudRig) wire.AppCallResult { return r.login(codeClient) },
			want: []string{"Connected to the cloud at https://", "as device A (client)."}, state: signedA,
			after: func(r *cloudRig) {
				if got := fmt.Sprint(r.cloud.registers); got != "[map[name:mbp orgs:[plane:ws] repos:[o/r]]]" || r.changes != 1 || !r.account.CanPlan() {
					t.Error(got, r.changes, r.account.CanPlan())
				}
			}},
		{name: "a device token", act: func(r *cloudRig) wire.AppCallResult { return r.login(tokenA) }, want: []string{"as device A"}, state: signedA},
		{name: "code of a reporter", act: func(r *cloudRig) wire.AppCallResult { return r.login(codeReporter) },
			want: []string{"This code is for a runner or a reporter. Make a code for a client in the console. Nothing was saved.",
				"Get a new code in the console: a code works one time. The console still shows the device R. Remove it there."}, state: nothing},
		{name: "old cloud", setup: func(r *cloudRig) { r.cloud.version = "2" }, act: func(r *cloudRig) wire.AppCallResult { return r.login(codeClient) },
			want: []string{"is too old. Nothing was saved."}, state: nothing},
		{name: "not a cloud", setup: func(r *cloudRig) { r.cloud.app = "x" }, act: func(r *cloudRig) wire.AppCallResult { return r.login(codeClient) },
			want: []string{"No OverSire cloud answers at https://"}, state: nothing},
		{name: "not https", act: func(r *cloudRig) wire.AppCallResult {
			return r.run("cloud.login", `{"url":"http://c.example","credential":"AAAABBBB"}`)
		}, want: []string{"Enter an https URL. Nothing was saved."}, state: nothing},
		{name: "no URL", act: func(r *cloudRig) wire.AppCallResult { return r.run("cloud.login", `{"credential":"AAAABBBB"}`) },
			want: []string{"Give the URL of the cloud."}, state: nothing},
		{name: "refused code", act: func(r *cloudRig) wire.AppCallResult { return r.login(codeRefused) },
			want: []string{"The pairing code is not valid or is too old. Get a new one in the console. Nothing was saved."}, state: nothing},
		{name: "register fails", setup: func(r *cloudRig) { r.cloud.failRegister = true }, act: func(r *cloudRig) wire.AppCallResult { return r.login(codeClient) },
			want: []string{"Register this Mac: ", "Nothing was saved."}, state: nothing,
			after: func(r *cloudRig) {
				if len(r.cloud.registers) != 3 || len(r.cloud.deleted) != 0 || r.changes != 0 {
					t.Error(len(r.cloud.registers), r.cloud.deleted, r.changes)
				}
			}},
		{name: "the database does not write", setup: func(r *cloudRig) {
			if err := r.db.Close(); err != nil {
				t.Fatal(err)
			}
		}, act: func(r *cloudRig) wire.AppCallResult { return r.login(codeClient) },
			want: []string{"The daemon did not save the sign-in. Nothing was saved."}, state: nothing,
			after: func(r *cloudRig) {
				if !slices.Equal(r.cloud.deleted, []string{"A"}) {
					t.Error(r.cloud.deleted)
				}
			}},
		{name: "connected already", setup: func(r *cloudRig) { r.login(codeClient) }, act: func(r *cloudRig) wire.AppCallResult { return r.login(codeClientB) },
			want: []string{"connected to the cloud at https://", "already. Run oversire cloud logout first."}, state: signedA},
		{name: "the cloud refuses the held token", setup: func(r *cloudRig) { r.login(codeClient); r.cloud.refused[tokenA] = true },
			act: func(r *cloudRig) wire.AppCallResult { return r.login(codeClientB) }, want: []string{"as device B"},
			state: "client=B " + tokenB + " tokens=[B] rows=[account.changed account.changed]"},
		{name: "logout", setup: func(r *cloudRig) { r.login(codeClient) }, act: func(r *cloudRig) wire.AppCallResult { return r.run("cloud.logout", `{}`) },
			want: []string{"Disconnected from the cloud. This Mac polls."}, state: "client=none tokens=[] rows=[account.changed account.removed]",
			after: func(r *cloudRig) {
				if res := r.run("cloud.logout", `{}`); res.Status != wire.AppCallNotAllowed || r.changes != 2 || r.account.CanPlan() {
					t.Error(res, r.changes)
				}
			}},
		{name: "off and on", setup: func(r *cloudRig) { r.login(codeClient) }, act: func(r *cloudRig) wire.AppCallResult { return r.run("cloud.setEnabled", `{"on":false}`) },
			want: []string{"Live updates are off."}, state: "client=none tokens=[A] rows=[account.changed settings.changed]",
			after: func(r *cloudRig) {
				again := r.run("cloud.setEnabled", `{"on":false}`)
				if again.Summary != "Live updates were off already." || r.changes != 2 || r.account.CanPlan() {
					t.Error(again, r.changes)
				}
				if res := r.run("cloud.setEnabled", `{"on":true}`); res.Status != wire.AppCallOK || r.changes != 3 || !r.account.CanPlan() {
					t.Error(res, r.changes)
				}
			}},
		{name: "on with no login", act: func(r *cloudRig) wire.AppCallResult { return r.run("cloud.setEnabled", `{"on":true}`) },
			want: []string{"Run oversire cloud login."}, state: nothing},
		{name: "status", setup: func(r *cloudRig) { r.login(codeClient) }, act: func(r *cloudRig) wire.AppCallResult { return r.run("cloud.status", `{}`) },
			want: []string{"OverSire Cloud: live."}, state: signedA,
			after: func(r *cloudRig) {
				want := `"hub":{"version":"5","events":3,"retentionHours":24,"rowsWrittenToday":6,"lastWebhookAt":"2026-11-30T12:08:00Z","devices":[{"name":"mbp","connected":true,"lag":0,"lastSeen":null}]},"device":"A","signedIn":true}`
				if !strings.Contains(r.answers.String(), want) || !strings.Contains(r.answers.String(), `{"enabled":true,"connected":true,"state":"live","url":"`+r.cloud.URL+`"`) {
					t.Error(r.answers.String())
				}
			}},
		{name: "runner code", setup: func(r *cloudRig) { r.login(codeClient) }, act: func(r *cloudRig) wire.AppCallResult { return r.run("cloud.runnerCode", `{}`) },
			want: []string{"Made a runner code."}, state: signedA,
			after: func(r *cloudRig) {
				if !strings.Contains(r.answers.String(), `{"code":"RUNNER99","hub":"`+r.cloud.URL+`"}`) {
					t.Error(r.answers.String())
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCloudRig(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			res := tc.act(r)
			for _, want := range tc.want {
				if !strings.Contains(res.Summary, want) {
					t.Errorf("summary %q lacks %q", res.Summary, want)
				}
			}
			if got := r.state(); got != tc.state {
				t.Errorf("state %s, want %s", got, tc.state)
			}
			if tc.after != nil {
				tc.after(r)
			}
			r.noSecrets()
		})
	}
}

// Each action that changes the sign-in refuses an agent and a paired CLI.
func TestAccountAccess(t *testing.T) {
	r := newCloudRig(t)
	for id, args := range map[string]string{"cloud.login": `{"url":"x","credential":"y"}`, "cloud.logout": `{}`, "cloud.setEnabled": `{"on":true}`, "cloud.runnerCode": `{}`} {
		agent, err := r.acts.Command(context.Background(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mbp"}, id, wire.ActionRequest{Args: json.RawMessage(args), Agent: "claude s"})
		if got := r.answered(agent, err).Summary; got != "An agent cannot run "+id+". Ask the user to run it." {
			t.Error(got)
		}
		cli, err := r.acts.Command(context.Background(), event.Actor{Type: wire.ActorHuman, Via: "cli", Machine: "mba"}, id, wire.ActionRequest{Args: json.RawMessage(args)})
		if got := r.answered(cli, err).Summary; got != id+" runs only from a CLI on mbp." {
			t.Error(got)
		}
	}
}

func TestHandover(t *testing.T) {
	const url = "https://cloud.example"
	const takenA = `200 {"taken":true,"signedOut":false}`
	const has = `200 {"taken":false,"signedOut":false}`
	const out = `200 {"taken":false,"signedOut":true}`
	hand := func(device, token string) func(r *cloudRig) (int, string) {
		return func(r *cloudRig) (int, string) { return r.hand(url, device, token) }
	}
	a, b := hand("A", tokenA), hand("B", tokenB)
	logout := func(r *cloudRig) (int, string) {
		res := r.run("cloud.logout", `{}`)
		return 0, string(res.Status)
	}
	login := func(code string) func(r *cloudRig) (int, string) {
		return func(r *cloudRig) (int, string) {
			// The cloud of the app refuses the old token, so a login replaces the sign-in.
			r.cloud.refused[tokenA] = code != codeClient
			res := r.login(code)
			r.cloud.refused[tokenA] = false
			return 0, string(res.Status)
		}
	}
	type step struct {
		do   func(r *cloudRig) (int, string)
		want string
	}
	ok := "0 ok"
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"not the home", []step{{func(r *cloudRig) (int, string) { r.home = "studio"; return a(r) }, `409 {"error":"studio is the home. It holds the sign-in to the cloud."}`}}},
		{"not https", []step{{func(r *cloudRig) (int, string) { return r.hand("http://cloud.example", "A", tokenA) }, `400 {"error":"Enter an https URL"}`}}},
		{"an agent", []step{{func(r *cloudRig) (int, string) { return r.hand(url, "A", tokenA, "claude") }, `403 {"error":"Only a person gives a sign-in. Run oversire cloud login."}`}}},
		{"a second start of the app", []step{{a, takenA}, {a, has}}},
		{"sign-out, then the app again", []step{{a, takenA}, {logout, ok}, {a, out}, {a, out}}},
		{"sign-out of two devices", []step{{a, takenA}, {logout, ok}, {login(codeClientB), ok}, {logout, ok}, {a, out}, {b, out}}},
		{"a login replaces the device", []step{{a, takenA}, {login(codeClientB), ok}, {a, has}, {logout, ok}, {a, out}}},
		{"a login with the device after its sign-out", []step{{a, takenA}, {logout, ok}, {login(codeClient), ok}, {a, has}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCloudRig(t)
			for i, s := range tc.steps {
				code, body := s.do(r)
				if got := fmt.Sprintf("%d %s", code, body); got != s.want {
					t.Fatalf("step %d: %s, want %s", i, got, s.want)
				}
			}
			r.noSecrets()
		})
	}
	t.Run("saves with no network call and no row", func(t *testing.T) {
		r := newCloudRig(t)
		a(r)
		if got := r.state(); got != "client=A "+tokenA+" tokens=[A] rows=[]" || r.cloud.requests != 0 || r.changes != 1 {
			t.Error(got, r.cloud.requests, r.changes)
		}
		r.noSecrets()
	})
}
