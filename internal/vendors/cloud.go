package vendors

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/settings"
)

// The lowest version of a cloud that a sign-in accepts.
const minCloud = 3

var (
	errNotIn = app.Refuse(app.Conflict, "This Mac is not connected to the cloud. Run oversire cloud login.")
	errBusy  = app.Refuse(app.Conflict, "A cloud login runs already. Try again in a moment.")
)

// Hub calls the JSON routes of the cloud. It is the network seam (hub.Caller). An empty token sends no credential.
// A nil in sends no body, and a nil out reads no answer. An answer that is not 2xx is an *app.RemoteError too.
type Hub interface {
	Do(ctx context.Context, hub, token, method, path string, in, out any) error
}

// CloudRows writes a row of the cloud account at once (usage.Events).
type CloudRows interface {
	Write(ctx context.Context, d event.Draft) error
}

// CloudLive is the state of the connection of this machine to the cloud.
type CloudLive struct {
	State     string          // connecting, live or error
	Error     string          // with error only
	Health    json.RawMessage // the last answer of GET /v1/health
	LastEvent time.Time
	LastPoll  time.Time
	Sync      any    // the state of the state sync; nil: it does not run
	SyncText  string // with Sync only
}

// CloudOptions configures Cloud. All fields are necessary.
type CloudOptions struct {
	DB     *store.DB // core.db: it keeps the sign-in
	Vault  secret.Vault
	Hub    Hub
	Home   func() (self bool, name string) // name is the home machine
	Name   string                          // the name of this machine
	Human  string                          // the actor of the rows of a person
	Tracks func() (repos, workspaces []string)
	Status func() CloudLive
	Rows   CloudRows
	Now    func() time.Time
	Log    *slog.Logger
}

// signInDoc is the stored sign-in. It never holds the token: the vault has it under the device id.
type signInDoc struct {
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

// Cloud is the sign-in of the home machine to OverSire Cloud.
type Cloud struct {
	o      CloudOptions
	docs   *store.Docs
	change sync.Mutex // one change at a time
	hooks  *Hooks     // nil: this daemon keeps no webhooks

	mu    sync.Mutex
	saved signInDoc
	token string // the value of the vault; "" until it is read
	watch []func()
}

// NewCloud reads the sign-in when there is one.
func NewCloud(ctx context.Context, o CloudOptions) (*Cloud, error) {
	c := &Cloud{o: o, docs: o.DB.Docs(cloudKind)}
	if _, err := c.docs.Get(ctx, cloudID, &c.saved); err != nil {
		return nil, fmt.Errorf("cloud: read the sign-in: %w", err)
	}
	return c, nil
}

// signed gives the sign-in and its token. An empty token: there is no sign-in.
func (c *Cloud) signed(ctx context.Context) (signInDoc, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == "" && c.saved.Device != "" {
		t, err := c.o.Vault.Get(ctx, c.saved.Device)
		if err != nil {
			c.o.Log.WarnContext(ctx, "cloud: the secret store gave no token", "err", err)
		}
		c.token = t
	}
	return c.saved, c.token
}

func (c *Cloud) current() signInDoc {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saved
}

// Client gives the client credential of this machine. ok is false with no sign-in or with live updates off.
func (c *Cloud) Client(ctx context.Context) (hub, device, token string, ok bool) {
	f, t := c.signed(ctx)
	if !f.On || t == "" {
		return "", "", "", false
	}
	return f.Hub, f.Device, t, true
}

// Call calls the cloud with the client token. With no sign-in it gives an *app.Refusal.
func (c *Cloud) Call(ctx context.Context, method, path string, in, out any) error {
	f, t := c.signed(ctx)
	if t == "" {
		return errNotIn
	}
	return c.o.Hub.Do(ctx, f.Hub, t, method, path, in, out)
}

// PairingCode makes a code for a runner or a reporter of this account, and gives the cloud that knows it.
func (c *Cloud) PairingCode(ctx context.Context, role string) (hub, code string, err error) {
	f, t := c.signed(ctx)
	if t == "" {
		return "", "", errNotIn
	}
	var out struct {
		Code string `json:"code"`
	}
	err = c.o.Hub.Do(ctx, f.Hub, t, "POST", "/v1/pairing", map[string]string{"role": role}, &out)
	return f.Hub, out.Code, err
}

// SetRetention sets how long the cloud keeps the events of the webhooks.
func (c *Cloud) SetRetention(ctx context.Context, who event.Actor, hours int) error {
	if err := c.Call(ctx, "PUT", "/v1/config", map[string]int{"retentionHours": hours}, nil); err != nil {
		return err
	}
	c.Row(ctx, who, "settings", settings.KindSettingsChanged, "Cloud settings changed from "+c.o.Name, map[string]any{
		"section": "cloud", "keys": []string{"retentionHours"}, "from": c.o.Name})
	return nil
}

// CanPlan tells if this machine can use the cloud for the Planner: signed in, on, and home.
func (c *Cloud) CanPlan() bool {
	f := c.current()
	self, _ := c.o.Home()
	return self && f.On && f.Device != ""
}

// Watch runs fn after each sign-in, sign-out, on, off and hand-over. fn must not block.
func (c *Cloud) Watch(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watch = append(c.watch, fn)
}

func (c *Cloud) notify() {
	c.mu.Lock()
	fns := slices.Clone(c.watch)
	c.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// Register tells the cloud what this machine watches.
func (c *Cloud) Register(ctx context.Context) error {
	f, t := c.signed(ctx)
	if t == "" {
		return errNotIn
	}
	repos, workspaces := c.o.Tracks()
	// An empty list can be a plan that is not read yet. It must not remove a registration.
	if len(repos) == 0 && len(workspaces) == 0 {
		return nil
	}
	return c.register(ctx, f.Hub, t, repos, workspaces)
}

// register tells the cloud the name of this device and what it watches.
func (c *Cloud) register(ctx context.Context, hub, token string, repos, workspaces []string) error {
	orgs := []string{}
	for _, w := range workspaces {
		orgs = append(orgs, "plane:"+w)
	}
	// The cloud refuses a null list.
	return c.o.Hub.Do(ctx, hub, token, "PUT", "/v1/devices/self",
		map[string]any{"name": c.o.Name, "repos": append([]string{}, repos...), "orgs": orgs}, nil)
}

// firstRegister is the register of a sign-in: at most 3 tries in 10 s.
func (c *Cloud) firstRegister(ctx context.Context, hub, token string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	repos, workspaces := c.o.Tracks()
	var err error
	for try := range 3 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(300 * time.Millisecond):
			}
		}
		if err = c.register(ctx, hub, token, repos, workspaces); err == nil {
			break
		}
	}
	return err
}

// Login signs this machine in with a pairing code or a device token. It saves all or nothing. note tells what a
// sign-in to a different account does not have.
func (c *Cloud) Login(ctx context.Context, rawURL, credential string, who event.Actor) (res CloudLoginResult, note string, err error) {
	res, moved, err := c.login(ctx, rawURL, credential, who)
	if err == nil && moved {
		// The health of a different account is not read yet, so the account has no webhook.
		_, note = c.hooks.missing(nil)
	}
	return res, note, err
}

// login is Login. moved tells that the sign-in is to a different hub or account.
func (c *Cloud) login(ctx context.Context, rawURL, credential string, who event.Actor) (res CloudLoginResult, moved bool, err error) {
	if !c.change.TryLock() {
		return res, false, errBusy
	}
	defer c.change.Unlock()
	old, oldToken := c.signed(ctx)
	rawURL = cmp.Or(strings.TrimSpace(rawURL), old.Hub)
	credential = strings.TrimSpace(credential)
	switch {
	case rawURL == "":
		return res, false, app.Refuse(app.Invalid, "Give the URL of the cloud.")
	case credential == "":
		return res, false, app.Refuse(app.Invalid, "Give the pairing code or the device token.")
	}
	if oldToken != "" {
		var me WhoAmI
		if c.o.Hub.Do(ctx, old.Hub, oldToken, "GET", "/v1/whoami", nil, &me) == nil {
			return res, false, app.Refuse(app.Conflict, "This Mac is connected to the cloud at %s already. Run oversire cloud logout first.", old.Hub)
		}
	}

	s := &signIn{c: c}
	reason := s.find(ctx, rawURL)
	if reason == "" {
		reason = s.identify(ctx, credential)
	}
	if reason == "" {
		reason = s.register(ctx)
	}
	if reason != "" {
		return res, false, s.fail(ctx, reason)
	}
	// The token is in the vault before the sign-in names it.
	ctx = context.WithoutCancel(ctx)
	next, reason := s.save(ctx, old)
	if reason != "" {
		return res, false, s.fail(ctx, reason)
	}
	c.notify()
	name := accountName(s.hub)
	c.Row(ctx, who, "account", KindAccountChanged, "Cloud account "+name+" logged in", map[string]any{
		"scope": "cloud", "account": name, "provider": "cloud", "action": "loggedIn", "secret": true, "device": s.me.DeviceID})
	return CloudLoginResult{URL: s.hub, Device: s.me.DeviceID, Role: s.me.Role}, otherCloud(old, next), nil
}

// signIn is one run of a login. Each step gives the reason of a failure, or "".
type signIn struct {
	c          *Cloud
	hub, token string
	paired     PairResult // empty when the credential is a device token
	me         WhoAmI
	registered bool
}

// fail takes the register back and gives the error of a sign-in that saved nothing.
func (s *signIn) fail(ctx context.Context, reason string) error {
	if s.registered {
		_ = s.c.o.Hub.Do(context.WithoutCancel(ctx), s.hub, s.token, "DELETE", "/v1/devices/"+url.PathEscape(s.me.DeviceID), nil, nil)
	}
	text := strings.TrimSuffix(reason, ".") + ". Nothing was saved."
	if s.paired.DeviceID != "" {
		text += fmt.Sprintf(" Get a new code in the console: a code works one time. The console still shows the device %s. Remove it there.", s.paired.DeviceID)
	}
	return errors.New(text)
}

// find checks that a cloud that is new enough answers at rawURL.
func (s *signIn) find(ctx context.Context, rawURL string) string {
	hub, ok := normalizeURL(rawURL)
	if !ok {
		return "Enter an https URL"
	}
	s.hub = hub
	var found struct{ App, Version string }
	err := s.c.o.Hub.Do(ctx, hub, "", "GET", "/", nil, &found)
	if err != nil || found.App != "oversire-cloud" && found.App != "cat-eye-relay" {
		return "No OverSire cloud answers at " + hub
	}
	if v, _ := strconv.Atoi(found.Version); v < minCloud {
		return "The cloud at " + hub + " is too old"
	}
	return ""
}

// identify gets the token of credential and checks that it is one of a client.
func (s *signIn) identify(ctx context.Context, credential string) string {
	s.token = credential
	if code, ok := pairingCode(credential); ok {
		err := s.c.o.Hub.Do(ctx, s.hub, "", "POST", "/pair", map[string]string{"code": code, "name": s.c.o.Name}, &s.paired)
		if answerCode(err) == 401 {
			return "The pairing code is not valid or is too old. Get a new one in the console."
		} else if err != nil {
			return "Pairing: " + err.Error()
		}
		s.token = s.paired.Token
	}
	err := s.c.o.Hub.Do(ctx, s.hub, s.token, "GET", "/v1/whoami", nil, &s.me)
	switch answerCode(err) {
	case 401, 403:
		return "The cloud rejected the token"
	case 404:
		return "The cloud at " + s.hub + " is too old"
	}
	switch {
	case err != nil:
		return err.Error()
	case s.me.Account == "" || s.me.HookRoute == "":
		return "The cloud at " + s.hub + " is too old"
	case s.me.Role != DeviceRoleClient:
		return "This code is for a runner or a reporter. Make a code for a client in the console."
	}
	return ""
}

func (s *signIn) register(ctx context.Context) string {
	if err := s.c.firstRegister(ctx, s.hub, s.token); err != nil {
		return "Register this Mac: " + err.Error()
	}
	s.registered = true
	return ""
}

// save keeps the token and then the sign-in, and deletes the token of the device before.
func (s *signIn) save(ctx context.Context, old signInDoc) (next signInDoc, reason string) {
	c, device := s.c, s.me.DeviceID
	if err := c.o.Vault.Set(ctx, device, s.token); err != nil {
		// Not the cause: the text of a child process can hold the value.
		return next, "The secret store did not keep the token"
	}
	next = signInDoc{V: 1, Hub: s.hub, Device: device, HookRoute: s.me.HookRoute, On: true, Hooked: old.Hooked,
		Ended: slices.DeleteFunc(slices.Clone(old.Ended), func(d string) bool { return d == device })}
	if old.Device != "" && old.Device != device {
		next.Ended = append(next.Ended, old.Device)
	}
	// A different account has none of the hooks. A login makes none for what the user follows already.
	if otherCloud(old, next) {
		next.Hooked = c.hooks.planNow()
	}
	if err := c.save(ctx, next, s.token); err != nil {
		c.o.Vault.Delete(ctx, device)
		return next, "The daemon did not save the sign-in"
	}
	if old.Device != "" && old.Device != device {
		c.o.Vault.Delete(ctx, old.Device)
	}
	return next, ""
}

// otherCloud tells if a sign-in is to a different hub or account than the one before.
func otherCloud(old, next signInDoc) bool {
	return old.HookRoute != next.HookRoute || old.Hub != "" && old.Hub != next.Hub
}

// answerCode gives the status of an answer of the cloud that is not 2xx, else 0.
func answerCode(err error) int {
	if e, ok := errors.AsType[*app.RemoteError](err); ok {
		return e.Code
	}
	return 0
}

// save writes the sign-in, then keeps it in memory.
func (c *Cloud) save(ctx context.Context, f signInDoc, token string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.write(ctx, f); err != nil {
		c.o.Log.ErrorContext(ctx, "cloud: save the sign-in", "err", err)
		return err
	}
	c.saved, c.token = f, token
	return nil
}

// keep changes a part of the sign-in of device. A sign-in that ended keeps nothing.
func (c *Cloud) keep(ctx context.Context, device string, change func(*signInDoc)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.saved.Device != device {
		return nil
	}
	f := c.saved
	change(&f)
	if err := c.write(ctx, f); err != nil {
		return err
	}
	c.saved = f
	return nil
}

// write saves f, also when the caller stops: the vault and the cloud have the change already.
func (c *Cloud) write(ctx context.Context, f signInDoc) error {
	return c.docs.Put(context.WithoutCancel(ctx), cloudID, f)
}

// Logout deletes the token of this machine. The hooks and the other machines stay.
func (c *Cloud) Logout(ctx context.Context, who event.Actor) error {
	if !c.change.TryLock() {
		return errBusy
	}
	defer c.change.Unlock()
	f := c.current()
	if f.Device == "" {
		return errNotIn
	}
	ended := slices.Clone(f.Ended)
	if !slices.Contains(ended, f.Device) {
		ended = append(ended, f.Device)
	}
	// The route and the plan stay, so that a login to the same account changes no hook.
	if err := c.save(ctx, signInDoc{V: 1, Ended: ended, HookRoute: f.HookRoute, Hooked: f.Hooked}, ""); err != nil {
		return errors.New("The daemon did not save the sign-out.") //nolint:staticcheck // a person reads the text
	}
	c.o.Vault.Delete(ctx, f.Device)
	c.notify()
	name := accountName(f.Hub)
	c.Row(ctx, who, "account-rm", KindAccountRemoved, "Cloud account "+name+" logged out", map[string]any{
		"scope": "cloud", "account": name, "provider": "cloud", "device": f.Device})
	return nil
}

// SetEnabled turns the live updates on or off. changed is false when they had that value.
func (c *Cloud) SetEnabled(on bool, who event.Actor) (changed bool, err error) {
	if !c.change.TryLock() {
		return false, errBusy
	}
	defer c.change.Unlock()
	f := c.current()
	switch {
	case on && f.Device == "":
		return false, errNotIn
	case f.On == on:
		return false, nil
	}
	if err := c.keep(context.Background(), f.Device, func(f *signInDoc) { f.On = on }); err != nil {
		return false, errors.New("The daemon did not save the setting.") //nolint:staticcheck // a person reads the text
	}
	c.notify()
	c.Row(context.Background(), who, "settings", settings.KindSettingsChanged, "Cloud settings changed from "+c.o.Name,
		map[string]any{"section": "cloud", "keys": []string{"enabled"}, "from": c.o.Name})
	return true, nil
}

// Take gets the sign-in that the app of the home machine holds. It makes no network call. The first connect checks
// the token.
func (c *Cloud) Take(ctx context.Context, h CloudHandover) (CloudHandoverAnswer, error) {
	var ans CloudHandoverAnswer
	if self, home := c.o.Home(); !self {
		return ans, app.Refuse(app.Conflict, "%s is the home. It holds the sign-in to the cloud.", home)
	}
	hub, ok := normalizeURL(h.Hub)
	if !ok {
		return ans, app.Refuse(app.Invalid, "Enter an https URL")
	}
	if h.Device == "" || h.Token == "" {
		return ans, app.Refuse(app.Invalid, "The sign-in is not valid.")
	}
	if !c.change.TryLock() {
		return ans, errBusy
	}
	defer c.change.Unlock()
	f := c.current()
	switch {
	case f.Device != "":
		return ans, nil
	case slices.Contains(f.Ended, h.Device):
		ans.SignedOut = true
		return ans, nil
	}
	if err := c.o.Vault.Set(ctx, h.Device, h.Token); err != nil {
		return ans, errors.New("The secret store did not keep the token.") //nolint:staticcheck // a person reads the text
	}
	if err := c.save(ctx, signInDoc{V: 1, Hub: hub, Device: h.Device, On: h.On, Ended: f.Ended}, h.Token); err != nil {
		c.o.Vault.Delete(ctx, h.Device)
		return ans, errors.New("The daemon did not save the sign-in.") //nolint:staticcheck // a person reads the text
	}
	c.notify()
	ans.Taken = true
	return ans, nil
}

// Row writes the event of a change of the cloud account or of what it holds. The ids are those of the app.
func (c *Cloud) Row(ctx context.Context, who event.Actor, verb, kind, summary string, payload map[string]any) {
	at := c.o.Now()
	data, _ := json.Marshal(payload) // the values are strings, lists and booleans
	err := c.o.Rows.Write(context.WithoutCancel(ctx), event.Draft{
		ID: fmt.Sprintf("app:%s:-:%s:%d", c.o.Name, verb, at.UnixMilli()), At: at, Kind: kind, Machine: c.o.Name,
		ActorType: who.Type, Actor: cmp.Or(who.Name, c.o.Human), Via: who.Via, Summary: summary, Payload: data})
	if err != nil {
		c.o.Log.WarnContext(ctx, "cloud: no event row", "kind", kind, "err", err)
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

// CloudStatus is the data of cloud.status. The app of earlier versions gave the same fields.
type CloudStatus struct {
	Enabled     bool        `json:"enabled"`
	Connected   bool        `json:"connected"`
	State       string      `json:"state"`
	Error       string      `json:"error,omitempty"`
	URL         string      `json:"url,omitempty"`
	LastEventAt *time.Time  `json:"lastEventAt,omitempty"`
	LastPoll    *time.Time  `json:"lastPoll,omitempty"`
	Hub         *statusInfo `json:"hub,omitempty"`
	Device      string      `json:"device,omitempty"`
	SignedIn    bool        `json:"signedIn"`
	Sync        any         `json:"sync,omitempty"`
	// MissingHooks counts the repos and workspaces with no webhook. MissingText says what to do.
	MissingHooks int    `json:"missingHooks,omitempty"`
	MissingText  string `json:"missingText,omitempty"`
}

type statusInfo struct {
	Version          *string        `json:"version"`
	Events           int            `json:"events"`
	RetentionHours   int            `json:"retentionHours"`
	RowsWrittenToday int            `json:"rowsWrittenToday"`
	LastWebhookAt    *time.Time     `json:"lastWebhookAt"`
	Devices          []statusDevice `json:"devices"`
}

type statusDevice struct {
	Name      string     `json:"name"`
	Connected bool       `json:"connected"`
	Lag       int        `json:"lag"`
	LastSeen  *time.Time `json:"lastSeen"`
}

// Status gives the state that this machine holds. It does not call the cloud. syncText goes with Sync.
func (c *Cloud) Status() (out CloudStatus, syncText string) {
	f := c.current()
	out = CloudStatus{Enabled: f.On, Connected: f.On && f.Device != "", State: "off", URL: f.Hub, Device: f.Device, SignedIn: f.Device != ""}
	live := c.o.Status()
	seconds := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		t = t.UTC().Truncate(time.Second)
		return &t
	}
	out.LastPoll = seconds(live.LastPoll)
	if out.Connected {
		out.State, out.Error, out.Hub = live.State, live.Error, hubStatus(live.Health)
		out.LastEventAt = seconds(live.LastEvent)
		if len(live.Health) > 0 {
			out.MissingHooks, out.MissingText = c.hooks.missing(live.Health)
		}
	}
	// With live updates off, the state line tells it all.
	if live.Sync != nil && (f.On || f.Device == "") {
		out.Sync, syncText = live.Sync, live.SyncText
	}
	return out, syncText
}

// hubStatus reads the answer of GET /v1/health. It gives nil when there is none.
func hubStatus(health json.RawMessage) *statusInfo {
	var h struct {
		Version                                  *string
		Events, RetentionHours, RowsWrittenToday int
		LastWebhookAt                            *int64 // in ms, as lastSeen
		Devices                                  []struct {
			ID, Name  string
			Connected bool
			Lag       int
			LastSeen  *int64
		}
	}
	if len(health) == 0 || json.Unmarshal(health, &h) != nil {
		return nil
	}
	at := func(ms *int64) *time.Time {
		if ms == nil {
			return nil
		}
		t := time.UnixMilli(*ms).UTC().Truncate(time.Second)
		return &t
	}
	out := &statusInfo{Version: h.Version, Events: h.Events, RetentionHours: h.RetentionHours, RowsWrittenToday: h.RowsWrittenToday,
		LastWebhookAt: at(h.LastWebhookAt), Devices: []statusDevice{}}
	for _, d := range h.Devices {
		out.Devices = append(out.Devices, statusDevice{Name: cmp.Or(d.Name, d.ID), Connected: d.Connected, Lag: d.Lag, LastSeen: at(d.LastSeen)})
	}
	return out
}
