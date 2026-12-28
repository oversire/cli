package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
)

const (
	maxText     = 300
	maxWaits    = 200
	defaultWait = 60 * time.Second
	idleWait    = 5 * time.Minute
	notHomeWait = time.Minute
	retryMin    = 30 * time.Second
	retryMax    = 5 * time.Minute
	settle      = 2 * time.Second
)

var (
	// ErrUnauthorized: the hub does not know the credential (401).
	ErrUnauthorized = errors.New("The hub refused the credential (401). Link the cloud alerts again in OverSire.") //nolint:staticcheck // a person reads the text
	// ErrRefused: the credential may not report (403).
	ErrRefused = errors.New("The hub refused the report (403). The device is not a reporter or a runner.") //nolint:staticcheck // a person reads the text
)

// Hub takes the reports.
type Hub interface {
	Report(ctx context.Context, r WaitReport) (WaitReportAnswer, error)
}

// Appender writes event rows (usage.Events).
type Appender interface {
	Append(ctx context.Context, drafts []event.Draft) ([]event.Record, error)
}

// Group tells the home of the group (fleet.Roster). No home means no group: this daemon is home.
type Group interface {
	Info() (id, home string)
	Self() fleet.GroupMember
}

type ReporterConfig struct {
	Machine string
	Book    *Book
	Checker *Checker
	Group   Group
	Rows    Appender
	// Runs gives the queued and running Verify runs of the group. nil: no queue check.
	Runs func(ctx context.Context) ([]checks.VerifyRun, error)
	Web  func() string // the base of the /go/ links; "" gives no link
	DB   *store.DB     // core.db; nil keeps no state
	Log  *slog.Logger
	Now  func() time.Time
}

// The state is one document in core.db.
const stateKind, stateID = "notify.alerts", "alerts"

// MoveState copies <data>/alerts.json into core.db, one time.
func MoveState(ctx context.Context, data string, db *store.DB) error {
	err := db.Docs(stateKind).Copy(ctx, data, "alerts.json", nil)
	// A file that does not read is an empty state. It does not stop the start.
	if _, unread := errors.AsType[*fs.PathError](err); unread {
		slog.WarnContext(ctx, "alerts: copy of the old state", "err", err)
		return nil
	}
	return err
}

// saved is the state: the last settings, the outcome cursor and the open queue waits.
type saved struct {
	Settings     ReporterSettings `json:"settings"`
	EverySec     int              `json:"everySec,omitempty"`
	Cursor       int64            `json:"cursor"`
	LastReportAt *time.Time       `json:"lastReportAt,omitempty"`
	Queues       []ReportedWait   `json:"queues,omitempty"`
}

// Reporter sends the open waits to the hub on each change and at the interval of the hub.
type Reporter struct {
	cfg  ReporterConfig
	docs *store.Docs // nil: no DB
	kick chan struct{}
	wake chan struct{}
	// Settle is the wait after a Kick, to combine a burst of rows.
	Settle time.Duration

	mu      sync.Mutex
	hub     Hub
	device  string
	refused bool
	fails   int
	err     string
	st      saved
}

func NewReporter(cfg ReporterConfig) *Reporter {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Web == nil {
		cfg.Web = func() string { return "" }
	}
	r := &Reporter{cfg: cfg, kick: make(chan struct{}, 1), wake: make(chan struct{}, 1), Settle: settle}
	if cfg.DB != nil {
		r.docs = cfg.DB.Docs(stateKind)
		if _, err := r.docs.Get(context.Background(), stateID, &r.st); err != nil {
			cfg.Log.Warn("alerts: the state is not valid", "err", err)
		}
	}
	if cfg.Runs != nil {
		cfg.Book.RestoreQueues(r.st.Queues)
	}
	return r
}

// SetHub takes a credential live. It clears a refusal and wakes the loop.
func (r *Reporter) SetHub(h Hub, device string) {
	r.mu.Lock()
	r.hub, r.device, r.refused, r.fails, r.err = h, device, false, 0, ""
	r.mu.Unlock()
	poke(r.wake)
}

// setError shows the failure of a link in the status.
func (r *Reporter) setError(text string) {
	r.mu.Lock()
	r.err = text
	r.mu.Unlock()
}

// Kick tells the loop that the open waits changed.
func (r *Reporter) Kick() { poke(r.kick) }

func poke(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Run reports until ctx ends. A Kick reports after Settle. While the reports fail, only SetHub cuts the wait.
func (r *Reporter) Run(ctx context.Context) error {
	// The first Tick serves a SetHub from before the start.
	select {
	case <-r.wake:
	default:
	}
	for {
		wait := r.Tick(ctx)
		r.mu.Lock()
		kick := r.kick
		if r.fails > 0 || r.refused || r.hub == nil {
			kick = nil
		}
		r.mu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		case <-r.wake:
			t.Stop()
		case <-kick:
			t.Stop()
			s := time.NewTimer(r.Settle)
			select {
			case <-ctx.Done():
				s.Stop()
				return nil
			case <-s.C:
			}
			select {
			case <-r.kick:
			default:
			}
		}
	}
}

// Home tells if this daemon is the home of the group, and names the home.
func (r *Reporter) Home() (bool, string) {
	_, home := r.cfg.Group.Info()
	return home == "" || home == r.cfg.Group.Self().Machine, home
}

// Tick sends one report when it can, and gives the wait to the next one.
func (r *Reporter) Tick(ctx context.Context) time.Duration {
	r.mu.Lock()
	hub, refused, st := r.hub, r.refused, r.st
	r.mu.Unlock()
	if hub == nil || refused {
		return idleWait
	}
	if home, _ := r.Home(); !home {
		return notHomeWait
	}
	rep := r.build(ctx, st)
	ans, err := hub.Report(ctx, rep)
	if err != nil {
		r.cfg.Book.Requeue(rep.Ended)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.err = err.Error()
		if errors.Is(err, ErrUnauthorized) || errors.Is(err, ErrRefused) {
			r.refused = true
			r.cfg.Log.Warn("alerts: the hub refused the reporter", "err", err) //nolint:sloglint // the line stays as it was
			return idleWait
		}
		r.fails++
		r.cfg.Log.Debug("alerts: report", "err", err, "fails", r.fails) //nolint:sloglint // the line stays as it was
		return min(retryMin<<min(r.fails-1, 4), retryMax)
	}
	return r.answered(ctx, st, ans)
}

// checkQueues puts the stuck Verify queues in the book and keeps them in the state.
func (r *Reporter) checkQueues(ctx context.Context) {
	if r.cfg.Runs == nil {
		return
	}
	runs, err := r.cfg.Runs(ctx)
	if err != nil {
		r.cfg.Log.Warn("alerts: read the Verify runs", "err", err) //nolint:sloglint // the line stays as it was
		return
	}
	r.cfg.Book.SetQueues(runs, r.cfg.Now())
	queues := r.cfg.Book.Queues()
	r.mu.Lock()
	changed := !slices.Equal(queues, r.st.Queues)
	r.st.Queues = queues
	st := r.st
	r.mu.Unlock()
	if changed {
		r.save(ctx, st)
	}
}

// save writes the state. The change is in memory, so the write must end also when the reporter stops.
func (r *Reporter) save(ctx context.Context, st saved) {
	if r.docs == nil {
		return
	}
	if err := r.docs.Put(context.WithoutCancel(ctx), stateID, st); err != nil {
		r.cfg.Log.WarnContext(ctx, "alerts: write the state", "err", err)
	}
}

// build makes the report from the book. It checks the Verify queues and the sessions of the machines with open waits first.
func (r *Reporter) build(ctx context.Context, st saved) WaitReport {
	r.checkQueues(ctx)
	machines := r.cfg.Book.Machines()
	if !slices.Contains(machines, r.cfg.Machine) {
		machines = append(machines, r.cfg.Machine)
	}
	checks := r.cfg.Checker.Check(ctx, machines)
	rep := WaitReport{Machine: r.cfg.Machine, At: r.cfg.Now().UTC(), Waits: []ReportedWait{}, Ended: []EndedWait{},
		Machines: []ReportedMachine{}, Ack: st.Cursor}
	for _, m := range machines {
		c := checks[m]
		if c.Reachable {
			r.cfg.Book.Gone(m, func(s string) bool { return c.Alive[s] })
		}
		rep.Machines = append(rep.Machines, ReportedMachine{Machine: m, CheckedAt: c.At.UTC(), Reachable: c.Reachable})
	}
	ended := r.cfg.Book.TakeEnded()
	if !st.Settings.Enabled {
		return rep
	}
	rep.Ended = ended
	web := r.cfg.Web()
	for _, w := range r.cfg.Book.Open() {
		if !slices.Contains(st.Settings.Requests, w.Report.Request) {
			continue
		}
		out := w.Report
		out.StartedAt = out.StartedAt.UTC()
		// The text of a queue wait holds no user text.
		if (st.Settings.IncludeText || out.Request == AlertVerifyQueue) && w.Text != "" {
			out.Text = app.ClipWithEllipsis(w.Text, maxText)
		}
		if web != "" && out.Item != "" {
			out.Link = strings.TrimRight(web, "/") + "/go/item/" + out.Item
		}
		rep.Waits = append(rep.Waits, out)
		if len(rep.Waits) == maxWaits {
			break
		}
	}
	return rep
}

// answered keeps the settings, writes the outcome rows and moves the cursor.
func (r *Reporter) answered(ctx context.Context, before saved, ans WaitReportAnswer) time.Duration {
	at := r.cfg.Now().UTC()
	next := saved{Settings: ans.Settings, EverySec: ans.EverySec, Cursor: before.Cursor, LastReportAt: &at}
	if len(ans.Outcomes) > 0 {
		if _, err := r.cfg.Rows.Append(ctx, OutcomeRows(r.cfg.Machine, ans.Outcomes)); err != nil {
			r.cfg.Log.Warn("alerts: write the outcome rows", "err", err) //nolint:sloglint // the line stays as it was
		} else {
			next.Cursor = ans.Cursor
		}
	} else {
		next.Cursor = ans.Cursor
	}
	r.mu.Lock()
	next.Queues = r.st.Queues
	r.st, r.fails, r.err = next, 0, ""
	r.mu.Unlock()
	r.save(ctx, next)
	// The alerts went on: send the open waits now.
	if ans.Settings.Enabled && !before.Settings.Enabled {
		return 0
	}
	if ans.EverySec <= 0 {
		return defaultWait
	}
	return time.Duration(ans.EverySec) * time.Second
}

// Status is the alert state for DaemonInfo.Alerts.
func (r *Reporter) Status() DaemonAlerts {
	home, _ := r.Home()
	r.mu.Lock()
	defer r.mu.Unlock()
	d := DaemonAlerts{Device: r.device, LastReportAt: r.st.LastReportAt, Error: r.err}
	switch {
	case r.hub == nil:
		d.State = AlertsUnpaired
	case r.refused:
		d.State = AlertsRefused
	case !home:
		d.State = AlertsNotHome
	case r.fails > 0:
		d.State = AlertsSilent
	case r.st.EverySec > 0 && !r.st.Settings.Enabled:
		d.State = AlertsOff
	default:
		d.State = AlertsReporting
	}
	return d
}

// Values of AlertOutcome.Kind.
const (
	OutcomeSent          = "sent"
	OutcomeSkipped       = "skipped"
	OutcomeChannelPaused = "channelPaused"
)

// One result of the cloud for the home daemon. The daemon writes one event row for each: alert.sent, alert.skipped
// or alert.channel_paused.
//
//contract:alerts
type AlertOutcome struct {
	Seq       int64        `json:"seq" contract:"minimum=1"`
	At        time.Time    `json:"at"`
	Kind      string       `json:"kind" contract:"enum=sent|skipped|channelPaused"`
	Wait      string       `json:"wait,omitempty"`
	Request   AlertRequest `json:"request,omitempty"`
	Machine   string       `json:"machine,omitempty" contract:"ref=daemon.MachineName"`
	Session   string       `json:"session,omitempty"`
	Repo      string       `json:"repo,omitempty"`
	Item      string       `json:"item,omitempty" contract:"ref=event.Key"`
	Reason    string       `json:"reason,omitempty" contract:"ref=SkipReason"`
	WaitedSec int          `json:"waitedSec,omitempty" contract:"minimum=0"`
	DelayMin  int          `json:"delayMin,omitempty" contract:"minimum=1"`
	// The number of channels that got the alert.
	Channels int `json:"channels,omitempty" contract:"minimum=0"`
	// The channel id of a paused channel.
	Channel     string `json:"channel,omitempty"`
	ChannelKind string `json:"channelKind,omitempty" contract:"ref=NotifierKind/properties/kind"`
	ChannelName string `json:"channelName,omitempty"`
	// The HTTP status that paused the channel.
	Status int `json:"status,omitempty"`
}

// OutcomeRows makes one event row for each outcome. The ids are fixed, so a repeat outcome adds no row.
// machine is the machine of a row with no wait. No row holds a URL or the request text.
func OutcomeRows(machine string, outcomes []AlertOutcome) []event.Draft {
	var out []event.Draft
	for _, o := range outcomes {
		if d, ok := o.row(machine); ok {
			out = append(out, d)
		}
	}
	return out
}

// row gives the event row of the outcome. ok is false when the outcome makes no row.
func (o AlertOutcome) row(machine string) (event.Draft, bool) {
	d := event.Draft{At: o.At, Item: o.Item, Repo: o.Repo, Session: o.Session, Corr: o.Wait, Machine: o.Machine,
		ActorType: event.ActorSystem, Actor: "cloud-alerts", Via: "cloud"}
	if d.At.IsZero() {
		return d, false
	}
	if o.Request == AlertVerifyQueue {
		d.Session = ""
	}
	var payload map[string]any
	switch o.Kind {
	case OutcomeSent:
		payload = o.sent(&d)
	case OutcomeSkipped:
		payload = o.skipped(&d)
	case OutcomeChannelPaused:
		payload = o.paused(&d, machine)
	}
	if payload == nil {
		return d, false
	}
	d.Payload, _ = json.Marshal(payload)
	return d, true
}

// sent, skipped and paused fill the row of their kind and give its payload. nil: no row.
func (o AlertOutcome) sent(d *event.Draft) map[string]any {
	if o.Wait == "" {
		return nil
	}
	delay := o.DelayMin
	if delay < 1 {
		delay = max(1, o.WaitedSec/60)
	}
	d.ID, d.Kind = "cloud-alert:"+o.Wait+":sent", KindAlertSent
	d.Summary = fmt.Sprintf("Alert sent: %s, after %d min, to %d %s", o.Request, delay, o.Channels, plural(o.Channels, "channel"))
	return map[string]any{"wait": o.Wait, "request": o.Request, "delayMin": delay, "channels": o.Channels}
}

func (o AlertOutcome) skipped(d *event.Draft) map[string]any {
	if o.Wait == "" {
		return nil
	}
	d.ID, d.Kind = "cloud-alert:"+o.Wait+":skipped", KindAlertSkipped
	why := skipText(o.Reason)
	if o.Request == AlertVerifyQueue && o.Reason == "sessionGone" {
		why = "ended: the queue is clear"
	}
	d.Summary = "No alert: " + string(o.Request) + " " + why + waited(o.WaitedSec)
	payload := map[string]any{"wait": o.Wait, "request": o.Request, "reason": o.Reason}
	if o.WaitedSec > 0 {
		payload["waitedSec"] = o.WaitedSec
	}
	return payload
}

func (o AlertOutcome) paused(d *event.Draft, machine string) map[string]any {
	if o.Channel == "" {
		return nil
	}
	d.ID, d.Kind = fmt.Sprintf("cloud-alert:channel:%s:paused:%d", o.Channel, o.At.UnixMilli()), KindAlertChannelPaused
	if d.Machine == "" {
		d.Machine = machine
	}
	name := o.ChannelName
	if name == "" {
		name = o.Channel
	}
	d.Summary = fmt.Sprintf("Alert channel %s paused: %s gave %d", name, title(o.ChannelKind), o.Status)
	payload := map[string]any{"channel": o.Channel, "kind": o.ChannelKind, "status": o.Status}
	if o.ChannelName != "" {
		payload["name"] = o.ChannelName
	}
	return payload
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func skipText(reason string) string {
	switch reason {
	case "answered":
		return "answered"
	case "newPrompt":
		return "ended by a new prompt"
	case "agentContinued":
		return "ended: the agent continued"
	case "sessionEnded":
		return "ended with the session"
	case "sessionGone":
		return "ended: the session is gone"
	case "alertsOff":
		return "while the alerts are off"
	case "requestOff":
		return "of a kind that is off"
	case "notPaid":
		return "on a plan with no alerts"
	case "noChannel":
		return "with no channel"
	case "beforeOn":
		return "from before the alerts went on"
	case "failed":
		return "because each channel failed"
	}
	return reason
}

func waited(sec int) string {
	switch {
	case sec >= 60:
		return fmt.Sprintf(" after %d min", sec/60)
	case sec > 0:
		return fmt.Sprintf(" after %d s", sec)
	}
	return ""
}

func title(kind string) string {
	if kind == "" {
		return "the channel"
	}
	return strings.ToUpper(kind[:1]) + kind[1:]
}
