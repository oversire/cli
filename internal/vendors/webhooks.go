package vendors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
)

const (
	hookQuiet = 5 * time.Second // many changes in this time make one run
	hookKeep  = time.Minute     // how long Rows keeps its answer

	hookLive        = "live"
	hookWaiting     = "waiting" // no delivery yet
	hookPollingOnly = "pollingOnly"
	hookError       = "error"
	hookUnknown     = "unknown"
)

var errUnknownPlan = app.Refuse(app.Conflict, "The list of your repos and workspaces is not complete yet. Check Settings, then try again.")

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

// HookVendors gives the adapters of the code host and of the trackers (Desk).
type HookVendors interface {
	Accounts() []AccountID
	Layer(AccountID) Layer
	Provider(context.Context, AccountID) (Adapter, error)
}

// HooksOptions configures Hooks. All fields are necessary.
type HooksOptions struct {
	Cloud   *Cloud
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

// InPlace tells that the webhook is there. It can have no delivery yet.
func (r HookRow) InPlace() bool { return r.State == hookLive || r.State == hookWaiting }

func (r HookRow) is(state, detail string) HookRow {
	r.State, r.Detail = state, detail
	return r
}

// failed gives the row of an error of the vendor.
func (r HookRow) failed(err error) HookRow {
	switch {
	case r.Vendor == "github" && (errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound)):
		r.Hint = "gh auth refresh -s admin:repo_hook"
		return r.is(hookPollingOnly, "No admin access")
	case r.Vendor != "github" && (errors.Is(err, ErrForbidden) || errors.Is(err, ErrUnauthorized)):
		return r.is(hookPollingOnly, "Not a workspace admin")
	}
	return r.is(hookError, app.Clip(err.Error(), 80))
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
	rows   []HookRow // the last answer of Rows or Repair
	rowsAt time.Time
}

// NewHooks joins the hooks to the sign-in: a login keeps the plan, and each change of the sign-in starts a run.
func NewHooks(o HooksOptions) *Hooks {
	k := &Hooks{o: o, kick: make(chan struct{}, 1)}
	o.Cloud.hooks = k
	o.Cloud.Watch(k.Changed)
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
	c := k.o.Cloud
	if !k.o.Owns() {
		return
	}
	hub, device, token, on := c.Client(ctx)
	if !on {
		return
	}
	plan, known := k.o.Plan()
	if !known {
		return
	}
	last := c.current().Hooked
	if last == nil {
		k.keep(ctx, device, plan)
		return
	}
	added, left := plan.minus(*last), last.minus(plan)
	if added.empty() && left.empty() {
		return
	}
	if err := c.register(ctx, hub, token, plan.Repos, plan.Workspaces); err != nil {
		k.o.Log.WarnContext(ctx, "cloud hooks: register", "err", err)
		return
	}
	k.apply(ctx, device, plan, added, left)
}

// apply makes the hooks of added, removes those of left and keeps plan.
func (k *Hooks) apply(ctx context.Context, device string, plan, added, left HookPlan) {
	k.work.Lock()
	defer k.work.Unlock()
	c, err := k.cloud(ctx)
	if err != nil {
		k.o.Log.WarnContext(ctx, "cloud hooks: read the cloud", "err", err)
		return
	}
	for _, t := range k.targets(added) {
		row := k.make(ctx, c, t)
		k.o.Log.InfoContext(ctx, "cloud hooks: new", "target", row.Target, "vendor", row.Vendor, "state", row.State, "detail", row.Detail)
	}
	k.remove(ctx, c, device, left)
	k.keep(ctx, device, plan)
}

// remove deletes the hooks of left. A hook that a different machine follows stays.
func (k *Hooks) remove(ctx context.Context, c hookCloud, device string, left HookPlan) {
	var others HookPlan
	for _, d := range c.health.Devices {
		if d.ID != device {
			others.Repos, others.Workspaces = append(others.Repos, d.Repos...), append(others.Workspaces, d.Orgs...)
		}
	}
	for _, repo := range left.Repos {
		if !hasFold(others.Repos, repo) {
			if err := k.removeRepo(ctx, c, repo); err != nil {
				k.o.Log.WarnContext(ctx, "cloud hooks: remove", "target", repo, "err", err)
			}
		}
	}
	for _, slug := range left.Workspaces {
		if !hasFold(others.Workspaces, "plane:"+slug) {
			if err := k.removeWorkspace(ctx, c, slug); err != nil {
				k.o.Log.WarnContext(ctx, "cloud hooks: remove", "target", slug, "err", err)
			}
		}
	}
}

func (k *Hooks) keep(ctx context.Context, device string, plan HookPlan) {
	if err := k.o.Cloud.keep(ctx, device, func(f *signInDoc) { f.Hooked = &plan }); err != nil {
		k.o.Log.WarnContext(ctx, "cloud hooks: save the plan", "err", err)
	}
}

// planNow gives the plan that a login to a different account keeps: no hook is made for it. nil: it is not known yet.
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
	hub, token string
	route      string // of the webhook URLs of the account
	health     hookHealth
}

func (k *Hooks) cloud(ctx context.Context) (hookCloud, error) {
	a := k.o.Cloud
	f, token := a.signed(ctx)
	if token == "" {
		return hookCloud{}, errNotIn
	}
	c := hookCloud{hub: f.Hub, token: token, route: f.HookRoute}
	// A sign-in that the app gave has no route yet.
	if c.route == "" {
		var me WhoAmI
		if err := k.call(ctx, c, "GET", "/v1/whoami", nil, &me); err != nil {
			return hookCloud{}, err
		}
		if me.HookRoute == "" {
			return hookCloud{}, errors.New("The cloud is too old.") //nolint:staticcheck // a person reads the text
		}
		c.route = me.HookRoute
		if err := a.keep(ctx, f.Device, func(f *signInDoc) { f.HookRoute = me.HookRoute }); err != nil {
			return hookCloud{}, err
		}
	}
	err := k.call(ctx, c, "GET", "/v1/health", nil, &c.health)
	return c, err
}

// call calls the cloud that c was read from.
func (k *Hooks) call(ctx context.Context, c hookCloud, method, path string, in, out any) error {
	return k.o.Cloud.o.Hub.Do(ctx, c.hub, c.token, method, path, in, out)
}

// urls gives the address of a new webhook and the address of the old relay.
func (c hookCloud) urls(t hookTarget) (string, string) {
	base := strings.TrimRight(c.hub, "/")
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

// hookAdapter gives the webhooks of the code host or of the tracker of a workspace. false: the vendor has none.
func hookAdapter[T any](ctx context.Context, v HookVendors, id AccountID) (T, bool, error) {
	var none T
	p, err := v.Provider(ctx, id)
	if err != nil {
		return none, false, err
	}
	m, ok := p.(T)
	return m, ok, nil
}

func (k *Hooks) repos(ctx context.Context, repo string) (RepoWebhookManager, bool, error) {
	owner, _, _ := strings.Cut(repo, "/")
	return hookAdapter[RepoWebhookManager](ctx, k.o.Vendors, AccountID{Provider: "github", ID: owner})
}

// repoHooks gives the hooks of repo at the two addresses of this cloud, the new address first.
func repoHooks(ctx context.Context, m RepoWebhookManager, c hookCloud, repo string) ([]RepoWebhook, error) {
	all, err := m.RepoWebhooks(ctx, repo)
	if err != nil {
		return nil, err
	}
	url, old := c.urls(hookTarget{repo, "github"})
	var out []RepoWebhook
	for _, u := range []string{url, old} {
		for _, h := range all {
			if h.URL == u {
				out = append(out, h)
			}
		}
	}
	return out, nil
}

func (k *Hooks) workspaceHooks(ctx context.Context, m WebhookManager, c hookCloud, t hookTarget) ([]Webhook, error) {
	all, err := m.Webhooks(ctx)
	if err != nil {
		return nil, err
	}
	url, old := c.urls(t)
	var out []Webhook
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
	if t.vendor == "github" {
		return k.checkRepo(ctx, c, t)
	}
	return k.checkWorkspace(ctx, c, t)
}

func (k *Hooks) ago(ms int64) string {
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

func (k *Hooks) checkRepo(ctx context.Context, c hookCloud, t hookTarget) HookRow {
	row := HookRow{Target: t.name, Vendor: t.vendor}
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
			detail += " · " + k.ago(*h.LastDelivery)
		}
		return row.is(hookLive, detail)
	case code == 401: // the cloud refused the signature
		return row.is(hookError, "Secret mismatch (401)")
	default:
		return row.is(hookError, "HTTP "+strconv.Itoa(code))
	}
}

func (k *Hooks) checkWorkspace(ctx context.Context, c hookCloud, t hookTarget) HookRow {
	row := HookRow{Target: t.name, Vendor: t.vendor}
	m, ok, err := hookAdapter[WebhookManager](ctx, k.o.Vendors, AccountID{Provider: t.vendor, ID: t.name})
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
		return row.is(hookLive, k.ago(*cloud.LastDelivery))
	}
	return row.is(hookWaiting, "")
}

// make makes or repairs one webhook, and tells the cloud.
func (k *Hooks) make(ctx context.Context, c hookCloud, t hookTarget) HookRow {
	if t.vendor == "github" {
		return k.makeRepo(ctx, c, t)
	}
	return k.makeWorkspace(ctx, c, t)
}

func (k *Hooks) makeRepo(ctx context.Context, c hookCloud, t hookTarget) HookRow {
	row := HookRow{Target: t.name, Vendor: t.vendor}
	url, _ := c.urls(t)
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
	if err := k.call(ctx, c, "GET", "/v1/webhook-secret", nil, &secret); err != nil {
		return row.failed(err)
	}
	id := ""
	if len(hooks) > 0 {
		id = hooks[0].ID
	}
	events := []string{"workflow_run", "workflow_job", "pull_request", "pull_request_review"}
	saved, err := m.SaveRepoWebhook(ctx, t.name, id, RepoWebhookSpec{URL: url, Secret: secret.Secret, Events: events})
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
		err = k.call(ctx, c, "PUT", "/v1/hooks/"+t.name, map[string]int{"hookId": n}, nil)
	}
	if err != nil {
		return row.failed(err)
	}
	return row.is(hookWaiting, "")
}

func (k *Hooks) makeWorkspace(ctx context.Context, c hookCloud, t hookTarget) HookRow {
	row := HookRow{Target: t.name, Vendor: t.vendor}
	url, _ := c.urls(t)
	m, ok, err := hookAdapter[WebhookManager](ctx, k.o.Vendors, AccountID{Provider: t.vendor, ID: t.name})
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
	if err := k.call(ctx, c, "PUT", "/v1/plane-hooks/"+t.name, map[string]string{"hookId": made.ID, "secret": made.Secret}, nil); err != nil {
		k.o.Log.WarnContext(ctx, "cloud hooks: the cloud did not save the secret", "target", t.name, "err", err)
		if err := m.UnregisterWebhook(context.WithoutCancel(ctx), made.ID); err != nil {
			k.o.Log.WarnContext(ctx, "cloud hooks: remove", "target", t.name, "err", err)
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
	return k.call(ctx, c, "DELETE", "/v1/hooks/"+repo, nil, nil)
}

func (k *Hooks) removeWorkspace(ctx context.Context, c hookCloud, slug string) error {
	h := c.health.workspace(slug)
	if h == nil {
		return nil
	}
	m, ok, err := hookAdapter[WebhookManager](ctx, k.o.Vendors, AccountID{Provider: "plane", ID: slug})
	if err != nil || !ok {
		return err
	}
	if err := m.UnregisterWebhook(ctx, h.HookID); err != nil {
		return err
	}
	return k.call(ctx, c, "DELETE", "/v1/plane-hooks/"+slug, nil, nil)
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

// view reads the state of each webhook.
func (k *Hooks) view(ctx context.Context, plan HookPlan, c hookCloud) []HookRow {
	targets := k.targets(plan)
	// A tracker with no webhooks polls. The plan does not name its workspaces.
	for _, id := range k.o.Vendors.Accounts() {
		// The store of the daemon has no webhook and does not poll.
		if id.Provider != "plane" && id.Provider != BuiltinID && k.o.Vendors.Layer(id) == LayerTracker {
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

func (k *Hooks) remember(rows []HookRow) []HookRow {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.rows, k.rowsAt = rows, k.o.Now()
	return rows
}

// Rows reads the state of each webhook. It keeps the answer for one minute.
func (k *Hooks) Rows(ctx context.Context) ([]HookRow, error) {
	k.mu.Lock()
	rows, fresh := k.rows, k.rows != nil && k.o.Now().Sub(k.rowsAt) < hookKeep
	k.mu.Unlock()
	if fresh {
		return rows, nil
	}
	plan, known := k.o.Plan()
	if !known {
		return nil, errUnknownPlan
	}
	c, err := k.cloud(ctx)
	if err != nil {
		return nil, err
	}
	return k.remember(k.view(ctx, plan, c)), nil
}

// Repair makes or repairs the webhooks of targets. With no target, it repairs each webhook that is not live.
func (k *Hooks) Repair(ctx context.Context, targets []string) ([]HookRow, error) {
	plan, known := k.o.Plan()
	if !known {
		return nil, errUnknownPlan
	}
	k.work.Lock()
	defer k.work.Unlock()
	c, err := k.cloud(ctx)
	if err != nil {
		return nil, err
	}
	rows := k.view(ctx, plan, c)
	for _, name := range targets {
		if !slices.ContainsFunc(rows, func(r HookRow) bool { return strings.EqualFold(r.Target, name) }) {
			return nil, app.Refuse(app.NotFound, "You do not follow %s.", name)
		}
	}
	for i, r := range rows {
		if hasFold(targets, r.Target) || len(targets) == 0 && r.State != hookLive {
			rows[i] = k.make(ctx, c, hookTarget{r.Target, r.Vendor})
		}
	}
	return k.remember(rows), nil
}
