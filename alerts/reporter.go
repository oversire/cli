package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/events"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/wire"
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
	ErrUnauthorized = errors.New("The hub refused the credential (401). Link the cloud alerts again in OverSire.")
	// ErrRefused: the credential may not report (403).
	ErrRefused = errors.New("The hub refused the report (403). The device is not a reporter or a runner.")
)

// Hub takes the reports.
type Hub interface {
	Report(ctx context.Context, r wire.WaitReport) (wire.WaitReportAnswer, error)
}

// HTTPHub posts the reports to <Base>/v1/alerts/report.
type HTTPHub struct {
	Base, Token string
	HTTP        events.Doer // nil is a client with a 30 s timeout
}

func (h *HTTPHub) Report(ctx context.Context, r wire.WaitReport) (wire.WaitReportAnswer, error) {
	var ans wire.WaitReportAnswer
	body, err := json.Marshal(r)
	if err != nil {
		return ans, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.Base, "/")+"/v1/alerts/report", bytes.NewReader(body))
	if err != nil {
		return ans, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.Token)
	client := h.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return ans, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return ans, ErrUnauthorized
	case http.StatusForbidden:
		return ans, ErrRefused
	default:
		return ans, fmt.Errorf("the hub answered %d: %s", resp.StatusCode, bytes.TrimSpace(data))
	}
	if err := json.Unmarshal(data, &ans); err != nil {
		return ans, fmt.Errorf("the hub answer is not valid: %w", err)
	}
	return ans, nil
}

// Appender writes event rows (events.Store).
type Appender interface {
	Append(ctx context.Context, drafts []wire.EventDraft) ([]wire.Event, error)
}

// Group tells the home of the group (group.Store). No home means no group: this daemon is home.
type Group interface {
	Info() (id, home string)
	Self() wire.GroupMember
}

type ReporterConfig struct {
	Machine string
	Book    *Book
	Checker *Checker
	Group   Group
	Rows    Appender
	// Runs gives the queued and running Verify runs of the group. nil: no queue check.
	Runs      func(ctx context.Context) ([]wire.VerifyRun, error)
	Web       func() string // the base of the /go/ links; "" gives no link
	StatePath string        // <data>/alerts.json
	Log       *slog.Logger
	Now       func() time.Time
}

// saved is the content of <data>/alerts.json: the last settings, the outcome cursor and the open queue waits.
type saved struct {
	Settings     wire.ReporterSettings `json:"settings"`
	EverySec     int                   `json:"everySec,omitempty"`
	Cursor       int64                 `json:"cursor"`
	LastReportAt *time.Time            `json:"lastReportAt,omitempty"`
	Queues       []wire.ReportedWait   `json:"queues,omitempty"`
}

// Reporter sends the open waits to the hub on each change and at the interval of the hub.
type Reporter struct {
	cfg  ReporterConfig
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
	if b, err := os.ReadFile(cfg.StatePath); err == nil {
		if err := json.Unmarshal(b, &r.st); err != nil {
			cfg.Log.Warn("alerts: the state file is not valid", "err", err)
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
			r.cfg.Log.Warn("alerts: the hub refused the reporter", "err", err)
			return idleWait
		}
		r.fails++
		r.cfg.Log.Debug("alerts: report", "err", err, "fails", r.fails)
		return min(retryMin<<(r.fails-1), retryMax)
	}
	return r.answered(ctx, st, ans)
}

// checkQueues puts the stuck Verify queues in the book and keeps them in the state file.
func (r *Reporter) checkQueues(ctx context.Context) {
	if r.cfg.Runs == nil {
		return
	}
	runs, err := r.cfg.Runs(ctx)
	if err != nil {
		r.cfg.Log.Warn("alerts: read the Verify runs", "err", err)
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
		r.save(st)
	}
}

func (r *Reporter) save(st saved) {
	if r.cfg.StatePath == "" {
		return
	}
	if err := config.WriteJSON(r.cfg.StatePath, st); err != nil {
		r.cfg.Log.Warn("alerts: write the state", "err", err)
	}
}

// build makes the report from the book. It checks the Verify queues and the sessions of the machines with open waits first.
func (r *Reporter) build(ctx context.Context, st saved) wire.WaitReport {
	r.checkQueues(ctx)
	machines := r.cfg.Book.Machines()
	if !slices.Contains(machines, r.cfg.Machine) {
		machines = append(machines, r.cfg.Machine)
	}
	checks := r.cfg.Checker.Check(ctx, machines)
	rep := wire.WaitReport{Machine: r.cfg.Machine, At: r.cfg.Now().UTC(), Waits: []wire.ReportedWait{}, Ended: []wire.EndedWait{},
		Machines: []wire.ReportedMachine{}, Ack: st.Cursor}
	for _, m := range machines {
		c := checks[m]
		if c.Reachable {
			r.cfg.Book.Gone(m, func(s string) bool { return c.Alive[s] })
		}
		rep.Machines = append(rep.Machines, wire.ReportedMachine{Machine: m, CheckedAt: c.At.UTC(), Reachable: c.Reachable})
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
		if (st.Settings.IncludeText || out.Request == wire.AlertVerifyQueue) && w.Text != "" {
			out.Text = wire.ClipWithEllipsis(w.Text, maxText)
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
func (r *Reporter) answered(ctx context.Context, before saved, ans wire.WaitReportAnswer) time.Duration {
	at := r.cfg.Now().UTC()
	next := saved{Settings: ans.Settings, EverySec: ans.EverySec, Cursor: before.Cursor, LastReportAt: &at}
	if len(ans.Outcomes) > 0 {
		if _, err := r.cfg.Rows.Append(ctx, OutcomeRows(r.cfg.Machine, ans.Outcomes)); err != nil {
			r.cfg.Log.Warn("alerts: write the outcome rows", "err", err)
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
	r.save(next)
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
func (r *Reporter) Status() wire.DaemonAlerts {
	home, _ := r.Home()
	r.mu.Lock()
	defer r.mu.Unlock()
	d := wire.DaemonAlerts{Device: r.device, LastReportAt: r.st.LastReportAt, Error: r.err}
	switch {
	case r.hub == nil:
		d.State = wire.AlertsUnpaired
	case r.refused:
		d.State = wire.AlertsRefused
	case !home:
		d.State = wire.AlertsNotHome
	case r.fails > 0:
		d.State = wire.AlertsSilent
	case r.st.EverySec > 0 && !r.st.Settings.Enabled:
		d.State = wire.AlertsOff
	default:
		d.State = wire.AlertsReporting
	}
	return d
}

// OutcomeRows makes one event row for each outcome. The ids are fixed, so a repeat outcome adds no row.
// machine is the machine of a row with no wait. No row holds a URL or the request text.
func OutcomeRows(machine string, outcomes []wire.AlertOutcome) []wire.EventDraft {
	var out []wire.EventDraft
	for _, o := range outcomes {
		d := wire.EventDraft{At: o.At, Item: o.Item, Repo: o.Repo, Session: o.Session, Corr: o.Wait, Machine: o.Machine,
			ActorType: wire.ActorSystem, Actor: "cloud-alerts", Via: "cloud"}
		if d.At.IsZero() {
			continue
		}
		queue := o.Request == wire.AlertVerifyQueue
		if queue {
			d.Session = ""
		}
		var payload map[string]any
		switch o.Kind {
		case wire.OutcomeSent:
			if o.Wait == "" {
				continue
			}
			delay := o.DelayMin
			if delay < 1 {
				delay = max(1, o.WaitedSec/60)
			}
			d.ID, d.Kind = "cloud-alert:"+o.Wait+":sent", wire.KindAlertSent
			d.Summary = fmt.Sprintf("Alert sent: %s, after %d min, to %d %s", o.Request, delay, o.Channels, plural(o.Channels, "channel"))
			payload = map[string]any{"wait": o.Wait, "request": o.Request, "delayMin": delay, "channels": o.Channels}
		case wire.OutcomeSkipped:
			if o.Wait == "" {
				continue
			}
			d.ID, d.Kind = "cloud-alert:"+o.Wait+":skipped", wire.KindAlertSkipped
			why := skipText(o.Reason)
			if queue && o.Reason == "sessionGone" {
				why = "ended: the queue is clear"
			}
			d.Summary = "No alert: " + string(o.Request) + " " + why + waited(o.WaitedSec)
			payload = map[string]any{"wait": o.Wait, "request": o.Request, "reason": o.Reason}
			if o.WaitedSec > 0 {
				payload["waitedSec"] = o.WaitedSec
			}
		case wire.OutcomeChannelPaused:
			if o.Channel == "" {
				continue
			}
			d.ID, d.Kind = fmt.Sprintf("cloud-alert:channel:%s:paused:%d", o.Channel, o.At.UnixMilli()), wire.KindAlertChannelPaused
			if d.Machine == "" {
				d.Machine = machine
			}
			name := o.ChannelName
			if name == "" {
				name = o.Channel
			}
			d.Summary = fmt.Sprintf("Alert channel %s paused: %s gave %d", name, title(o.ChannelKind), o.Status)
			payload = map[string]any{"channel": o.Channel, "kind": o.ChannelKind, "status": o.Status}
			if o.ChannelName != "" {
				payload["name"] = o.ChannelName
			}
		default:
			continue
		}
		d.Payload, _ = json.Marshal(payload)
		out = append(out, d)
	}
	return out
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
