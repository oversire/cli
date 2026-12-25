package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// The lowest version of a cloud that a sign-in accepts.
const minCloud = 3

var cloudApps = []string{"oversire-cloud", "cat-eye-relay"}

var (
	errNotIn = action.NotAllowed("This Mac is not connected to the cloud. Run oversire cloud login.")
	errBusy  = action.NotAllowed("A cloud login runs already. Try again in a moment.")
)

// Appender writes event rows (events.Store).
type Appender interface {
	Append(ctx context.Context, drafts []wire.EventDraft) ([]wire.Event, error)
}

// Live is the state of the connection of this machine to the hub.
type Live struct {
	State     string          // connecting, live or error
	Error     string          // with error only
	Health    json.RawMessage // the last answer of GET /v1/health
	LastEvent time.Time
	LastPoll  time.Time
	Sync      any    // the state of the state sync; nil: it does not run
	SyncText  string // with Sync only
}

// AccountOptions configures the Account. All fields are necessary.
type AccountOptions struct {
	Path   string // <data>/cloud.json
	Vault  secret.Vault
	HTTP   *http.Client
	Home   func() (self bool, name string) // name is the home machine
	Name   string                          // the name of this machine
	Human  string                          // the actor of the rows of a person
	Tracks func() (repos, workspaces []string)
	Status func() Live
	Rows   Appender
	Now    func() time.Time
	Log    *slog.Logger
}

// accountFile is cloud.json. It never holds the token: the vault has it under the device id.
type accountFile struct {
	V         int    `json:"v"`
	Hub       string `json:"hub,omitempty"`
	Device    string `json:"device,omitempty"`
	HookRoute string `json:"hookRoute,omitempty"`
	On        bool   `json:"on"`
	// Hooked is the plan of the last run of the webhooks. nil: the next known plan becomes it, with no new hook.
	Hooked *HookPlan `json:"hooked,omitempty"`
	// Ended holds the devices that a person signed out or replaced here. A hand-over does not bring them back.
	Ended []string `json:"ended,omitempty"`
}

// Account is the sign-in of the home machine to OverSire Cloud.
type Account struct {
	o      AccountOptions
	change sync.Mutex // one change at a time
	hooks  *Hooks     // nil: this daemon keeps no webhooks

	mu    sync.Mutex
	file  accountFile
	token string // the value of the vault; "" until it is read
	watch []func()
}

// NewAccount reads the file of the sign-in when it exists.
func NewAccount(o AccountOptions) (*Account, error) {
	a := &Account{o: o}
	data, err := os.ReadFile(o.Path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &a.file)
	}
	if err != nil {
		return nil, fmt.Errorf("cloud: read %s: %w", o.Path, err)
	}
	return a, nil
}

// signed gives the sign-in and its token. An empty token: there is no sign-in.
func (a *Account) signed(ctx context.Context) (accountFile, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token == "" && a.file.Device != "" {
		t, err := a.o.Vault.Get(ctx, a.file.Device)
		if err != nil {
			a.o.Log.Warn("cloud: the secret store gave no token", "err", err)
		}
		a.token = t
	}
	return a.file, a.token
}

func (a *Account) current() accountFile {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.file
}

func (a *Account) api(hub, token string) *API { return &API{Hub: hub, Token: token, HTTP: a.o.HTTP} }

// Client gives the client credential of this machine. ok is false with no sign-in or with live updates off.
func (a *Account) Client(ctx context.Context) (hub, device, token string, ok bool) {
	f, t := a.signed(ctx)
	if !f.On || t == "" {
		return "", "", "", false
	}
	return f.Hub, f.Device, t, true
}

// API calls the hub with the client token.
func (a *Account) API(ctx context.Context) (*API, error) {
	f, t := a.signed(ctx)
	if t == "" {
		return nil, errNotIn
	}
	return a.api(f.Hub, t), nil
}

// CanPlan tells if this machine can use the cloud for the Planner: signed in, on, and home.
func (a *Account) CanPlan() bool {
	f := a.current()
	self, _ := a.o.Home()
	return self && f.On && f.Device != ""
}

// Watch runs fn after each sign-in, sign-out, on, off and hand-over. fn must not block.
func (a *Account) Watch(fn func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.watch = append(a.watch, fn)
}

func (a *Account) notify() {
	a.mu.Lock()
	fns := slices.Clone(a.watch)
	a.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// Register tells the hub what this machine watches.
func (a *Account) Register(ctx context.Context) error {
	api, err := a.API(ctx)
	if err != nil {
		return err
	}
	repos, workspaces := a.o.Tracks()
	// An empty list can be a plan that is not read yet. It must not remove a registration.
	if len(repos) == 0 && len(workspaces) == 0 {
		return nil
	}
	return api.Register(ctx, a.o.Name, repos, orgs(workspaces))
}

func orgs(workspaces []string) []string {
	out := []string{}
	for _, w := range workspaces {
		out = append(out, "plane:"+w)
	}
	return out
}

// Login signs this machine in with a pairing code or a device token. It saves all or nothing.
func (a *Account) Login(ctx context.Context, rawURL, credential string, who server.Who) (wire.CloudLoginResult, error) {
	var res wire.CloudLoginResult
	if !a.change.TryLock() {
		return res, errBusy
	}
	defer a.change.Unlock()
	old, oldToken := a.signed(ctx)
	rawURL = cmp.Or(strings.TrimSpace(rawURL), old.Hub)
	credential = strings.TrimSpace(credential)
	switch {
	case rawURL == "":
		return res, action.NotAllowed("Give the URL of the cloud.")
	case credential == "":
		return res, action.NotAllowed("Give the pairing code or the device token.")
	}
	if oldToken != "" {
		if _, err := a.api(old.Hub, oldToken).WhoAmI(ctx); err == nil {
			return res, action.NotAllowed("This Mac is connected to the cloud at %s already. Run oversire cloud logout first.", old.Hub)
		}
	}

	var paired wire.PairResult // empty when the credential is a device token
	registered := false
	var api *API
	var me wire.WhoAmI
	fail := func(reason string) (wire.CloudLoginResult, error) {
		if registered {
			_ = api.Do(context.WithoutCancel(ctx), http.MethodDelete, "/v1/devices/"+url.PathEscape(me.DeviceID), nil, nil)
		}
		text := strings.TrimSuffix(reason, ".") + ". Nothing was saved."
		if paired.DeviceID != "" {
			text += fmt.Sprintf(" Get a new code in the console: a code works one time. The console still shows the device %s. Remove it there.", paired.DeviceID)
		}
		return wire.CloudLoginResult{}, errors.New(text)
	}

	hub, ok := normalizeURL(rawURL)
	if !ok {
		return fail("Enter an https URL")
	}
	var found struct{ App, Version string }
	if err := a.api(hub, "").Do(ctx, http.MethodGet, "/", nil, &found); err != nil || !slices.Contains(cloudApps, found.App) {
		return fail("No OverSire cloud answers at " + hub)
	}
	if v, _ := strconv.Atoi(found.Version); v < minCloud {
		return fail("The cloud at " + hub + " is too old")
	}
	token := credential
	if code, ok := pairingCode(credential); ok {
		err := a.api(hub, "").Do(ctx, http.MethodPost, "/pair", map[string]string{"code": code, "name": a.o.Name}, &paired)
		if e, ok := errors.AsType[*StatusError](err); ok && e.Code == http.StatusUnauthorized {
			return fail("The pairing code is not valid or is too old. Get a new one in the console.")
		} else if err != nil {
			return fail("Pairing: " + err.Error())
		}
		token = paired.Token
	}
	api = a.api(hub, token)
	me, err := api.WhoAmI(ctx)
	if e, ok := errors.AsType[*StatusError](err); ok {
		switch e.Code {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fail("The cloud rejected the token")
		case http.StatusNotFound:
			return fail("The cloud at " + hub + " is too old")
		}
	}
	switch {
	case err != nil:
		return fail(err.Error())
	case me.Account == "" || me.HookRoute == "":
		return fail("The cloud at " + hub + " is too old")
	case me.Role != wire.DeviceRoleClient:
		return fail("This code is for a runner or a reporter. Make a code for a client in the console.")
	}
	if err := a.firstRegister(ctx, api); err != nil {
		return fail("Register this Mac: " + err.Error())
	}
	registered = true

	// The token is in the vault before the file names it.
	ctx = context.WithoutCancel(ctx)
	if err := a.o.Vault.Set(ctx, me.DeviceID, token); err != nil {
		// Not the cause: the text of a child process can hold the value.
		return fail("The secret store did not keep the token")
	}
	next := accountFile{V: 1, Hub: hub, Device: me.DeviceID, HookRoute: me.HookRoute, On: true, Hooked: old.Hooked,
		Ended: slices.DeleteFunc(slices.Clone(old.Ended), func(d string) bool { return d == me.DeviceID })}
	if old.Device != "" && old.Device != me.DeviceID {
		next.Ended = append(next.Ended, old.Device)
	}
	// Another account has none of the hooks. A login makes none for what the user follows already.
	if otherCloud(old, next) {
		next.Hooked = a.hooks.planNow()
	}
	if err := a.save(next, token); err != nil {
		a.o.Vault.Delete(ctx, me.DeviceID)
		return fail("The daemon did not save the sign-in")
	}
	if old.Device != "" && old.Device != me.DeviceID {
		a.o.Vault.Delete(ctx, old.Device)
	}
	a.notify()
	name := accountName(hub)
	a.Row(ctx, who, "account", wire.KindAccountChanged, "Cloud account "+name+" logged in", map[string]any{
		"scope": "cloud", "account": name, "provider": "cloud", "action": "loggedIn", "secret": true, "device": me.DeviceID})
	return wire.CloudLoginResult{URL: hub, Device: me.DeviceID, Role: me.Role}, nil
}

// otherCloud tells if a sign-in is to another hub or another account than the one before.
func otherCloud(old, next accountFile) bool {
	return old.HookRoute != next.HookRoute || old.Hub != "" && old.Hub != next.Hub
}

// firstRegister is the register of a sign-in: at most 3 tries in 10 s.
func (a *Account) firstRegister(ctx context.Context, api *API) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	repos, workspaces := a.o.Tracks()
	var err error
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(300 * time.Millisecond):
			}
		}
		if err = api.Register(ctx, a.o.Name, repos, orgs(workspaces)); err == nil {
			break
		}
	}
	return err
}

// save writes the file, then keeps the sign-in in memory.
func (a *Account) save(f accountFile, token string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := config.WriteJSON(a.o.Path, f); err != nil {
		a.o.Log.Error("cloud: save the sign-in", "err", err)
		return err
	}
	a.file, a.token = f, token
	return nil
}

// keep changes a part of the file of the sign-in of device. A sign-in that ended keeps nothing.
func (a *Account) keep(device string, change func(*accountFile)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file.Device != device {
		return nil
	}
	f := a.file
	change(&f)
	if err := config.WriteJSON(a.o.Path, f); err != nil {
		return err
	}
	a.file = f
	return nil
}

// Logout deletes the token of this machine. The hooks and the other machines stay.
func (a *Account) Logout(ctx context.Context, who server.Who) error {
	if !a.change.TryLock() {
		return errBusy
	}
	defer a.change.Unlock()
	f := a.current()
	if f.Device == "" {
		return errNotIn
	}
	ended := slices.Clone(f.Ended)
	if !slices.Contains(ended, f.Device) {
		ended = append(ended, f.Device)
	}
	// The route and the plan stay, so that a login to the same account changes no hook.
	if err := a.save(accountFile{V: 1, Ended: ended, HookRoute: f.HookRoute, Hooked: f.Hooked}, ""); err != nil {
		return errors.New("The daemon did not save the sign-out.")
	}
	a.o.Vault.Delete(ctx, f.Device)
	a.notify()
	name := accountName(f.Hub)
	a.Row(ctx, who, "account-rm", wire.KindAccountRemoved, "Cloud account "+name+" logged out", map[string]any{
		"scope": "cloud", "account": name, "provider": "cloud", "device": f.Device})
	return nil
}

// SetEnabled turns the live updates on or off. changed is false when they had that value.
func (a *Account) SetEnabled(on bool, who server.Who) (changed bool, err error) {
	if !a.change.TryLock() {
		return false, errBusy
	}
	defer a.change.Unlock()
	f := a.current()
	switch {
	case on && f.Device == "":
		return false, errNotIn
	case f.On == on:
		return false, nil
	}
	if err := a.keep(f.Device, func(f *accountFile) { f.On = on }); err != nil {
		return false, errors.New("The daemon did not save the setting.")
	}
	a.notify()
	a.Row(context.Background(), who, "settings", wire.KindSettingsChanged, "Cloud settings changed from "+a.o.Name, map[string]any{
		"section": "cloud", "keys": []string{"enabled"}, "from": a.o.Name})
	return true, nil
}

// Take gets the sign-in that the app of the home machine holds. It makes no network call. The first connect checks
// the token.
func (a *Account) Take(ctx context.Context, h wire.CloudHandover) (wire.CloudHandoverAnswer, error) {
	var ans wire.CloudHandoverAnswer
	if self, home := a.o.Home(); !self {
		return ans, server.Refuse(server.Conflict, "%s is the home. It holds the sign-in to the cloud.", home)
	}
	hub, ok := normalizeURL(h.Hub)
	if !ok {
		return ans, server.Refuse(server.Invalid, "Enter an https URL")
	}
	if h.Device == "" || h.Token == "" {
		return ans, server.Refuse(server.Invalid, "The sign-in is not valid.")
	}
	if !a.change.TryLock() {
		return ans, server.Refuse(server.Conflict, "%s", errBusy)
	}
	defer a.change.Unlock()
	f := a.current()
	switch {
	case f.Device != "":
		return ans, nil
	case slices.Contains(f.Ended, h.Device):
		ans.SignedOut = true
		return ans, nil
	}
	if err := a.o.Vault.Set(ctx, h.Device, h.Token); err != nil {
		return ans, errors.New("The secret store did not keep the token.")
	}
	if err := a.save(accountFile{V: 1, Hub: hub, Device: h.Device, On: h.On, Ended: f.Ended}, h.Token); err != nil {
		a.o.Vault.Delete(ctx, h.Device)
		return ans, errors.New("The daemon did not save the sign-in.")
	}
	a.notify()
	ans.Taken = true
	return ans, nil
}

// Row writes the event of a change of the cloud account or of what it holds. The ids are those of the app.
func (a *Account) Row(ctx context.Context, who server.Who, verb, kind, summary string, payload map[string]any) {
	at := a.o.Now()
	data, _ := json.Marshal(payload)
	_, err := a.o.Rows.Append(context.WithoutCancel(ctx), []wire.EventDraft{{
		ID: fmt.Sprintf("app:%s:-:%s:%d", a.o.Name, verb, at.UnixMilli()), At: at, Kind: kind, Machine: a.o.Name,
		ActorType: who.Type, Actor: cmp.Or(who.Name, a.o.Human), Via: who.Via, Summary: summary, Payload: data}})
	if err != nil {
		a.o.Log.Warn("cloud: no event row", "kind", kind, "err", err)
	}
}

// accountName is cloud:<host>.
func accountName(hub string) string {
	if u, err := url.Parse(hub); err == nil && u.Hostname() != "" {
		return "cloud:" + u.Hostname()
	}
	return "cloud"
}

// normalizeURL gives the URL with https and no end slash. ok is false when it is not an https URL.
func normalizeURL(raw string) (string, bool) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	return s, err == nil && u.Scheme == "https" && u.Hostname() != ""
}

// pairingCode tells if s is a pairing code, and gives it with no dash or space. Else s is a device token.
func pairingCode(s string) (string, bool) {
	code := strings.ToUpper(strings.Join(strings.Fields(strings.ReplaceAll(s, "-", "")), ""))
	return code, len(code) == 8 && strings.Trim(code, "0123456789ABCDEFGHJKMNPQRSTVWXYZ") == ""
}

// Routes gives the hand-over of a sign-in.
func (a *Account) Routes() []server.Route {
	return []server.Route{{Pattern: "PUT /v1/cloud/account", Access: server.HostOnly,
		Handle: server.HumanOnly("Only a person gives a sign-in. Run oversire cloud login.", a.put)}}
}

func (a *Account) put(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	var in wire.CloudHandover
	// Not the cause: its text can hold a part of the body.
	if err != nil || wire.Decode(body, &in) != nil {
		server.WriteError(w, http.StatusBadRequest, "The sign-in is not valid.")
		return
	}
	ans, err := a.Take(r.Context(), in)
	if err != nil {
		server.Fail(w, err)
		return
	}
	server.WriteJSON(w, http.StatusOK, ans)
}
