package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	hookQuiet = 5 * time.Second // many changes in this time make one run
	hookKeep  = time.Minute     // how long cloud.hooks keeps its answer

	hookLive        = "live"
	hookWaiting     = "waiting" // no delivery yet
	hookPollingOnly = "pollingOnly"
	hookError       = "error"
	hookUnknown     = "unknown"
)

var (
	hookEvents     = []string{"workflow_run", "workflow_job", "pull_request", "pull_request_review"}
	errUnknownPlan = action.NotAllowed("The list of your repos and workspaces is not complete yet. Check Settings, then try again.")
)

// HookPlan is what the user follows. Each entry needs a webhook.
type HookPlan struct {
	Repos      []string `json:"repos"`
	Workspaces []string `json:"workspaces"` // of Plane
}

// minus gives the entries of p that are not in q.
func (p HookPlan) minus(q HookPlan) HookPlan {
	without := func(a, b []string) (out []string) {
		for _, x := range a {
			if !hasFold(b, x) {
				out = append(out, x)
			}
		}
		return out
	}
	return HookPlan{Repos: without(p.Repos, q.Repos), Workspaces: without(p.Workspaces, q.Workspaces)}
}

func (p HookPlan) empty() bool { return len(p.Repos)+len(p.Workspaces) == 0 }

func hasFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// HookVendors gives the adapters of the code host and of the trackers (vendors.Desk).
type HookVendors interface {
	Accounts() []wire.AccountID
	Layer(wire.AccountID) provider.Layer
	Provider(context.Context, wire.AccountID) (provider.Provider, error)
}

// HooksOptions configures Hooks. All fields are necessary.
type HooksOptions struct {
	Account *Account
	Owns    func() bool             // this daemon owns the automatic work
	Plan    func() (HookPlan, bool) // false: the plan is not known, so no hook changes
	Unset   func() bool             // there are no settings yet
	Vendors HookVendors
	Now     func() time.Time
	Log     *slog.Logger
}

// HookRow is the state of the webhook of one repo or workspace.
type HookRow struct {
	Target string `json:"target"`
	Vendor string `json:"vendor"`
	State  string `json:"state"`
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

func (r HookRow) is(state, detail string) HookRow {
	r.State, r.Detail = state, detail
	return r
}

// failed gives the row of an error of the vendor.
func (r HookRow) failed(err error) HookRow {
	switch {
	case r.Vendor == "github" && (errors.Is(err, provider.ErrForbidden) || errors.Is(err, provider.ErrNotFound)):
		r.Hint = "gh auth refresh -s admin:repo_hook"
		return r.is(hookPollingOnly, "No admin access")
	case r.Vendor != "github" && (errors.Is(err, provider.ErrForbidden) || errors.Is(err, provider.ErrUnauthorized)):
		return r.is(hookPollingOnly, "Not a workspace admin")
	}
	text := []rune(err.Error())
	return r.is(hookError, string(text[:min(len(text), 80)]))
}

// hookHealth is the part of GET /v1/health that the hooks use.
type hookHealth struct {
	Devices []struct {
		ID          string
		Repos, Orgs []string
	}
	Hooks      []cloudHook
	PlaneHooks []cloudPlaneHook
}

type cloudHook struct {
	Repo         string // lower case
	HookID       int
	LastDelivery *int64 // in ms
}

type cloudPlaneHook struct {
	Workspace, HookID string
	LastDelivery      *int64
}

func (h hookHealth) repo(repo string) *cloudHook {
	if i := slices.IndexFunc(h.Hooks, func(x cloudHook) bool { return strings.EqualFold(x.Repo, repo) }); i >= 0 {
		return &h.Hooks[i]
	}
	return nil
}

func (h hookHealth) workspace(slug string) *cloudPlaneHook {
	if i := slices.IndexFunc(h.PlaneHooks, func(x cloudPlaneHook) bool { return strings.EqualFold(x.Workspace, slug) }); i >= 0 {
		return &h.PlaneHooks[i]
	}
	return nil
}

// Hooks keeps the webhooks of the repos and workspaces that the user follows (OVERSIRE-1280).
type Hooks struct {
	o    HooksOptions
	kick chan struct{}
	work sync.Mutex // one make, repair or removal at a time

	mu     sync.Mutex
	rows   []HookRow // the last answer of cloud.hooks
	rowsAt time.Time
}

// NewHooks joins the hooks to the sign-in: a login keeps the plan, and each change of the sign-in starts a run.
func NewHooks(o HooksOptions) *Hooks {
	k := &Hooks{o: o, kick: make(chan struct{}, 1)}
	o.Account.hooks = k
	o.Account.Watch(k.Changed)
	return k
}

// Changed tells that the plan or the sign-in can be different. It does not block.
func (k *Hooks) Changed() {
	k.mu.Lock()
	k.rows = nil
	k.mu.Unlock()
	select {
	case k.kick <- struct{}{}:
	default:
	}
}

// Run makes and removes the webhooks after the changes of the plan. It returns after ctx ends.
func (k *Hooks) Run(ctx context.Context) {
	k.Changed()
	for {
		select {
		case <-ctx.Done():
			return
		case <-k.kick:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(hookQuiet):
		}
		select {
		case <-k.kick:
		default:
		}
		k.pass(ctx)
	}
}

// pass compares the plan with the plan of the last run.
func (k *Hooks) pass(ctx context.Context) {
	a := k.o.Account
	if !k.o.Owns() {
		return
	}
	hub, device, token, on := a.Client(ctx)
	if !on {
		return
	}
	plan, known := k.o.Plan()
	if !known {
		return
	}
	last := a.current().Hooked
	if last == nil {
		k.keep(device, plan)
		return
	}
	added, left := plan.minus(*last), last.minus(plan)
	if added.empty() && left.empty() {
		return
	}
	api := a.api(hub, token)
	if err := api.Register(ctx, a.o.Name, plan.Repos, orgs(plan.Workspaces)); err != nil {
		k.o.Log.Warn("cloud hooks: register", "err", err)
		return
	}
	k.work.Lock()
	defer k.work.Unlock()
	c, err := k.cloud(ctx)
	if err != nil {
		k.o.Log.Warn("cloud hooks: read the cloud", "err", err)
		return
	}
	for _, t := range k.targets(added) {
		row := k.make(ctx, c, t)
		k.o.Log.Info("cloud hooks: new", "target", row.Target, "vendor", row.Vendor, "state", row.State, "detail", row.Detail)
	}
	// Another machine that follows it keeps the hook.
	var others HookPlan
	for _, d := range c.health.Devices {
		if d.ID != device {
			others.Repos, others.Workspaces = append(others.Repos, d.Repos...), append(others.Workspaces, d.Orgs...)
		}
	}
	for _, repo := range left.Repos {
		if !hasFold(others.Repos, repo) {
			if err := k.removeRepo(ctx, c, repo); err != nil {
				k.o.Log.Warn("cloud hooks: remove", "target", repo, "err", err)
			}
		}
	}
	for _, slug := range left.Workspaces {
		if !hasFold(others.Workspaces, "plane:"+slug) {
			if err := k.removeWorkspace(ctx, c, slug); err != nil {
				k.o.Log.Warn("cloud hooks: remove", "target", slug, "err", err)
			}
		}
	}
	k.keep(device, plan)
}

func (k *Hooks) keep(device string, plan HookPlan) {
	if err := k.o.Account.keep(device, func(f *accountFile) { f.Hooked = &plan }); err != nil {
		k.o.Log.Warn("cloud hooks: save the plan", "err", err)
	}
}

// planNow gives the plan that a login to another account keeps: no hook is made for it. nil: it is not known yet.
func (k *Hooks) planNow() *HookPlan {
	if k == nil {
		return nil
	}
	if plan, known := k.o.Plan(); known {
		return &plan
	}
	if k.o.Unset() {
		return &HookPlan{}
	}
	return nil
}

// missing gives the sentence about the entries of the plan with no webhook in health. A nil health has none.
func (k *Hooks) missing(health json.RawMessage) (int, string) {
	if k == nil {
		return 0, ""
	}
	plan, known := k.o.Plan()
	var h hookHealth
	if !known || health != nil && json.Unmarshal(health, &h) != nil {
		return 0, ""
	}
	n := 0
	for _, repo := range plan.Repos {
		if h.repo(repo) == nil {
			n++
		}
	}
	for _, slug := range plan.Workspaces {
		if h.workspace(slug) == nil {
			n++
		}
	}
	if n == 0 {
		return 0, ""
	}
	return n, fmt.Sprintf("%d of your repos and workspaces have no webhook for this account. Run oversire cloud hooks repair.", n)
}

// hookCloud is what the work on the hooks reads from the cloud.
type hookCloud struct {
	api    *API
	route  string // of the webhook URLs of the account
	health hookHealth
}

func (k *Hooks) cloud(ctx context.Context) (hookCloud, error) {
	a := k.o.Account
	api, err := a.API(ctx)
	if err != nil {
		return hookCloud{}, err
	}
	f := a.current()
	c := hookCloud{api: api, route: f.HookRoute}
	// A sign-in that the app gave has no route yet.
	if c.route == "" {
		me, err := api.WhoAmI(ctx)
		if err != nil {
			return hookCloud{}, err
		}
		if me.HookRoute == "" {
			return hookCloud{}, errors.New("The cloud is too old.")
		}
		c.route = me.HookRoute
		if err := a.keep(f.Device, func(f *accountFile) { f.HookRoute = me.HookRoute }); err != nil {
			return hookCloud{}, err
		}
	}
	return c, api.Do(ctx, http.MethodGet, "/v1/health", nil, &c.health)
}

// urls gives the address of a new webhook and the address of the old relay.
func (c hookCloud) urls(t hookTarget) (string, string) {
	base := strings.TrimRight(c.api.Hub, "/")
	if t.vendor == "github" {
		return base + "/hooks/github/" + c.route, base + "/webhook"
	}
	return base + "/hooks/plane/" + c.route + "." + t.name, base + "/plane/" + t.name
}

type hookTarget struct{ name, vendor string }

// targets gives the repos and workspaces of the plan.
func (k *Hooks) targets(plan HookPlan) []hookTarget {
	var out []hookTarget
	for _, repo := range plan.Repos {
		out = append(out, hookTarget{repo, "github"})
	}
	for _, slug := range plan.Workspaces {
		out = append(out, hookTarget{slug, "plane"})
	}
	return out
}

// adapter gives the webhooks of the code host or of the tracker of a workspace.
func adapter[T any](ctx context.Context, v HookVendors, id wire.AccountID) (T, bool, error) {
	var none T
	p, err := v.Provider(ctx, id)
	if err != nil {
		return none, false, err
	}
	m, ok := p.(T)
	return m, ok, nil
}

func (k *Hooks) repos(ctx context.Context, repo string) (provider.RepoWebhookManager, bool, error) {
	owner, _, _ := strings.Cut(repo, "/")
	return adapter[provider.RepoWebhookManager](ctx, k.o.Vendors, wire.AccountID{Provider: "github", ID: owner})
}

// repoHooks gives the hooks of repo at the two addresses of this cloud, the new address first.
func repoHooks(ctx context.Context, m provider.RepoWebhookManager, c hookCloud, repo string) ([]provider.RepoWebhook, error) {
	all, err := m.RepoWebhooks(ctx, repo)
	if err != nil {
		return nil, err
	}
	url, old := c.urls(hookTarget{repo, "github"})
	var out []provider.RepoWebhook
	for _, u := range []string{url, old} {
		for _, h := range all {
			if h.URL == u {
				out = append(out, h)
			}
		}
	}
	return out, nil
}

func (k *Hooks) workspaceHooks(ctx context.Context, m provider.WebhookManager, c hookCloud, t hookTarget) ([]provider.Webhook, error) {
	all, err := m.Webhooks(ctx)
	if err != nil {
		return nil, err
	}
	url, old := c.urls(t)
	var out []provider.Webhook
	for _, u := range []string{url, old} {
		for _, h := range all {
			if h.URL == u {
				out = append(out, h)
			}
		}
	}
	return out, nil
}

// check reads the state of one webhook.
func (k *Hooks) check(ctx context.Context, c hookCloud, t hookTarget) HookRow {
	row := HookRow{Target: t.name, Vendor: t.vendor}
	ago := func(ms int64) string {
		d := max(k.o.Now().Sub(time.UnixMilli(ms)), 0)
		switch {
		case d < time.Minute:
			return fmt.Sprintf("%ds ago", int(d.Seconds()))
		case d < time.Hour:
			return fmt.Sprintf("%dm ago", int(d.Minutes()))
		case d < 24*time.Hour:
			return fmt.Sprintf("%dh ago", int(d.Hours()))
		}
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	if t.vendor == "github" {
		m, ok, err := k.repos(ctx, t.name)
		if err != nil {
			return row.failed(err)
		}
		if !ok {
			return row.is(hookPollingOnly, "polls only")
		}
		hooks, err := repoHooks(ctx, m, c, t.name)
		switch {
		case err != nil:
			return row.failed(err)
		case len(hooks) == 0:
			return row.is(hookError, "No hook")
		case !hooks[0].Active:
			return row.is(hookError, "Off at GitHub. Repair it.")
		}
		switch code := hooks[0].LastStatus; {
		case code == 0:
			return row.is(hookWaiting, "")
		case code/100 == 2:
			detail := strconv.Itoa(code)
			if h := c.health.repo(t.name); h != nil && h.LastDelivery != nil {
				detail += " · " + ago(*h.LastDelivery)
			}
			return row.is(hookLive, detail)
		case code == http.StatusUnauthorized:
			return row.is(hookError, "Secret mismatch (401)")
		default:
			return row.is(hookError, "HTTP "+strconv.Itoa(code))
		}
	}
	m, ok, err := adapter[provider.WebhookManager](ctx, k.o.Vendors, wire.AccountID{Provider: t.vendor, ID: t.name})
	if err != nil {
		return row.failed(err)
	}
	if !ok {
		return row.is(hookPollingOnly, "polls only")
	}
	hooks, err := k.workspaceHooks(ctx, m, c, t)
	if err != nil {
		return row.failed(err)
	}
	cloud := c.health.workspace(t.name)
	switch {
	case len(hooks) == 0 && cloud == nil:
		return row.is(hookUnknown, "")
	case len(hooks) == 0:
		return row.is(hookError, "No hook")
	case !hooks[0].Active:
		return row.is(hookError, "Off in Plane. Repair it.")
	case cloud == nil || cloud.HookID != hooks[0].ID:
		return row.is(hookError, "The relay has no secret. Repair it.")
	case cloud.LastDelivery != nil:
		return row.is(hookLive, ago(*cloud.LastDelivery))
	}
	return row.is(hookWaiting, "")
}

// make makes or repairs one webhook, and tells the cloud.
func (k *Hooks) make(ctx context.Context, c hookCloud, t hookTarget) HookRow {
	row := HookRow{Target: t.name, Vendor: t.vendor}
	url, _ := c.urls(t)
	if t.vendor == "github" {
		m, ok, err := k.repos(ctx, t.name)
		if err != nil {
			return row.failed(err)
		}
		if !ok {
			return row.is(hookPollingOnly, "polls only")
		}
		hooks, err := repoHooks(ctx, m, c, t.name)
		if err != nil {
			return row.failed(err)
		}
		var secret struct{ Secret string }
		if err := c.api.Do(ctx, http.MethodGet, "/v1/webhook-secret", nil, &secret); err != nil {
			return row.failed(err)
		}
		id := ""
		if len(hooks) > 0 {
			id = hooks[0].ID
		}
		saved, err := m.SaveRepoWebhook(ctx, t.name, id, provider.RepoWebhookSpec{URL: url, Secret: secret.Secret, Events: hookEvents})
		if err != nil {
			return row.failed(err)
		}
		// Two hooks of one repo send each event two times.
		for _, extra := range hooks[min(1, len(hooks)):] {
			if err := m.DeleteRepoWebhook(ctx, t.name, extra.ID); err != nil {
				return row.failed(err)
			}
		}
		n, err := strconv.Atoi(saved.ID)
		if err == nil {
			err = c.api.Do(ctx, http.MethodPut, "/v1/hooks/"+t.name, map[string]int{"hookId": n}, nil)
		}
		if err != nil {
			return row.failed(err)
		}
		return row.is(hookWaiting, "")
	}
	m, ok, err := adapter[provider.WebhookManager](ctx, k.o.Vendors, wire.AccountID{Provider: t.vendor, ID: t.name})
	if err != nil {
		return row.failed(err)
	}
	if !ok {
		return row.is(hookPollingOnly, "polls only")
	}
	hooks, err := k.workspaceHooks(ctx, m, c, t)
	if err != nil {
		return row.failed(err)
	}
	if cloud := c.health.workspace(t.name); len(hooks) == 1 && hooks[0].URL == url && hooks[0].Active && cloud != nil && cloud.HookID == hooks[0].ID {
		return k.check(ctx, c, t)
	}
	// Plane gives a secret only for a new hook.
	for _, h := range hooks {
		if err := m.UnregisterWebhook(ctx, h.ID); err != nil {
			return row.failed(err)
		}
	}
	made, err := m.RegisterWebhook(ctx, url)
	if err != nil {
		return row.failed(err)
	}
	if err := c.api.Do(ctx, http.MethodPut, "/v1/plane-hooks/"+t.name, map[string]string{"hookId": made.ID, "secret": made.Secret}, nil); err != nil {
		k.o.Log.Warn("cloud hooks: the cloud did not save the secret", "target", t.name, "err", err)
		if err := m.UnregisterWebhook(context.WithoutCancel(ctx), made.ID); err != nil {
			k.o.Log.Warn("cloud hooks: remove", "target", t.name, "err", err)
		}
		return row.is(hookError, "The relay did not save the secret")
	}
	return row.is(hookWaiting, "")
}

// removeRepo deletes the hook that the cloud names, at GitHub and then in the cloud.
func (k *Hooks) removeRepo(ctx context.Context, c hookCloud, repo string) error {
	h := c.health.repo(repo)
	if h == nil {
		return nil
	}
	m, ok, err := k.repos(ctx, repo)
	if err != nil || !ok {
		return err
	}
	if err := m.DeleteRepoWebhook(ctx, repo, strconv.Itoa(h.HookID)); err != nil {
		return err
	}
	return c.api.Do(ctx, http.MethodDelete, "/v1/hooks/"+repo, nil, nil)
}

func (k *Hooks) removeWorkspace(ctx context.Context, c hookCloud, slug string) error {
	h := c.health.workspace(slug)
	if h == nil {
		return nil
	}
	m, ok, err := adapter[provider.WebhookManager](ctx, k.o.Vendors, wire.AccountID{Provider: "plane", ID: slug})
	if err != nil || !ok {
		return err
	}
	if err := m.UnregisterWebhook(ctx, h.HookID); err != nil {
		return err
	}
	return c.api.Do(ctx, http.MethodDelete, "/v1/plane-hooks/"+slug, nil, nil)
}

// Forget deletes the Plane hook of a workspace before its token goes, also when other machines use it.
// The caller logs the error and goes on.
func (k *Hooks) Forget(ctx context.Context, workspace string) error {
	k.work.Lock()
	defer k.work.Unlock()
	c, err := k.cloud(ctx)
	if errors.Is(err, errNotIn) {
		return nil
	}
	if err != nil {
		return err
	}
	return k.removeWorkspace(ctx, c, workspace)
}

// Actions gives the webhook entries of the table of actions.
func (k *Hooks) Actions() []action.Spec {
	return []action.Spec{
		{ID: "cloud.hooks", Title: "Webhooks of the cloud", Kind: action.Read, Command: "cloud hooks",
			Help: "Reads the state of the webhook of each repo and Plane workspace that you follow. It asks GitHub and Plane, and keeps the answer for 60 s.",
			Run:  k.show},
		{ID: "cloud.repairHooks", Title: "Repair the webhooks", Kind: action.Change, Command: "cloud hooks repair",
			Help:      "Makes or repairs the webhooks. With no target, it repairs each hook that is not live. A person runs it on the home machine.",
			HumanOnly: true, HostOnly: true, Run: k.repair,
			Args: []action.Arg{{Name: "targets", Type: action.Strings, Help: "Repos as owner/name, or workspaces."}}},
		{ID: "cloud.setRetention", Title: "Set how long the cloud keeps events", Kind: action.Settings, Command: "cloud retention",
			Help: "Sets the hours that OverSire Cloud keeps the events of the webhooks.",
			Run:  k.o.Account.setRetention,
			Args: []action.Arg{{Name: "hours", Type: action.Int, Required: true, Help: "1 to 720."}}},
	}
}

// view reads the state of each webhook.
func (k *Hooks) view(ctx context.Context, plan HookPlan, c hookCloud) []HookRow {
	targets := k.targets(plan)
	// A tracker with no webhooks polls. The plan does not name its workspaces.
	for _, id := range k.o.Vendors.Accounts() {
		if id.Provider != "plane" && k.o.Vendors.Layer(id) == provider.LayerTracker {
			targets = append(targets, hookTarget{id.ID, id.Provider})
		}
	}
	rows := make([]HookRow, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() { rows[i] = k.check(ctx, c, t) }) // the gate of each vendor limits the calls
	}
	wg.Wait()
	return rows
}

func (k *Hooks) answer(rows []HookRow) action.Answer {
	k.mu.Lock()
	k.rows, k.rowsAt = rows, k.o.Now()
	k.mu.Unlock()
	return hookAnswer(rows)
}

func hookAnswer(rows []HookRow) action.Answer {
	live := 0
	for _, r := range rows {
		if r.State == hookLive || r.State == hookWaiting {
			live++
		}
	}
	return action.Answer{Summary: fmt.Sprintf("%d of %d webhooks are in place.", live, len(rows)),
		Data: map[string][]HookRow{"hooks": append([]HookRow{}, rows...)}}
}

func (k *Hooks) show(ctx context.Context, _ action.Call) (action.Answer, error) {
	k.mu.Lock()
	rows, fresh := k.rows, k.rows != nil && k.o.Now().Sub(k.rowsAt) < hookKeep
	k.mu.Unlock()
	if fresh {
		return hookAnswer(rows), nil
	}
	plan, known := k.o.Plan()
	if !known {
		return action.Answer{}, errUnknownPlan
	}
	c, err := k.cloud(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	return k.answer(k.view(ctx, plan, c)), nil
}

func (k *Hooks) repair(ctx context.Context, call action.Call) (action.Answer, error) {
	_, home := k.o.Account.o.Home()
	if err := call.AtHome(home); err != nil {
		return action.Answer{}, err
	}
	var in struct{ Targets []string }
	if err := call.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	plan, known := k.o.Plan()
	if !known {
		return action.Answer{}, errUnknownPlan
	}
	k.work.Lock()
	defer k.work.Unlock()
	c, err := k.cloud(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	rows := k.view(ctx, plan, c)
	for _, name := range in.Targets {
		if !slices.ContainsFunc(rows, func(r HookRow) bool { return strings.EqualFold(r.Target, name) }) {
			return action.Answer{}, action.NotAllowed("You do not follow %s.", name)
		}
	}
	for i, r := range rows {
		if hasFold(in.Targets, r.Target) || len(in.Targets) == 0 && r.State != hookLive {
			rows[i] = k.make(ctx, c, hookTarget{r.Target, r.Vendor})
		}
	}
	return k.answer(rows), nil
}

func (a *Account) setRetention(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct{ Hours int }
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	if in.Hours < 1 || in.Hours > 720 {
		return action.Answer{}, action.NotAllowed("Give hours from 1 to 720.")
	}
	api, err := a.API(ctx)
	if err != nil {
		return action.Answer{}, err
	}
	if err := api.Do(ctx, http.MethodPut, "/v1/config", map[string]int{"retentionHours": in.Hours}, nil); err != nil {
		return action.Answer{}, err
	}
	a.Row(ctx, c.Who, "settings", wire.KindSettingsChanged, "Cloud settings changed from "+a.o.Name, map[string]any{
		"section": "cloud", "keys": []string{"retentionHours"}, "from": a.o.Name})
	return action.Answer{Summary: fmt.Sprintf("The cloud keeps events for %d h.", in.Hours), Data: map[string]int{"hours": in.Hours}}, nil
}
