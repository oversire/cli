package alerts

import (
	"log/slog"
	"time"

	"github.com/oversire/cli/internal/session"
)

// The event kinds of the cloud alerts.
const (
	KindAlertSent           = "alert.sent"
	KindAlertSkipped        = "alert.skipped"
	KindAlertChannelAdded   = "alert.channel_added"
	KindAlertChannelRemoved = "alert.channel_removed"
	KindAlertChannelTested  = "alert.channel_tested"
	KindAlertChannelPaused  = "alert.channel_paused"
)

// The kind of request that a wait shows. turnQuestion is a question at the end of a turn. verifyQueue is a stuck
// Verify queue of a machine. Open set: a reader keeps a value that it does not know.
//
//contract:alerts
type AlertRequest string

const (
	AlertPermission   AlertRequest = "permission"
	AlertQuestion     AlertRequest = "question"
	AlertPlan         AlertRequest = "plan"
	AlertTurnQuestion AlertRequest = "turnQuestion"
	AlertVerifyQueue  AlertRequest = "verifyQueue"
)

// AlertRequests are the kinds that a client can set.
var AlertRequests = []AlertRequest{AlertPermission, AlertQuestion, AlertPlan, AlertTurnQuestion, AlertVerifyQueue} //nolint:gochecknoglobals // the list of the kinds, also for the command

// One open wait in a report. text is present only when includeText is on. For verifyQueue, text is always present
// and holds no user text.
//
//contract:alerts
type ReportedWait struct {
	// The wait id: the id of the wait.started row.
	ID string `json:"id" contract:"minLength=1 maxLength=300"`
	// The session of the wait. For verifyQueue: verify-queue:<machine>.
	Session   string       `json:"session" contract:"minLength=1"`
	Machine   string       `json:"machine" contract:"ref=daemon.MachineName"`
	Request   AlertRequest `json:"request"`
	StartedAt time.Time    `json:"startedAt"`
	Repo      string       `json:"repo,omitempty"`
	Project   string       `json:"project,omitempty"`
	Item      string       `json:"item,omitempty" contract:"ref=event.Key"`
	Agent     string       `json:"agent,omitempty" contract:"ref=AlertAgent"`
	// The question or the command. For verifyQueue: the counts and the wait of the queue.
	Text string `json:"text,omitempty" contract:"maxLength=300"`
	// A link that opens the session.
	Link string `json:"link,omitempty"`
}

// One wait that ended since the last report.
//
//contract:alerts
type EndedWait struct {
	ID  string          `json:"id" contract:"ref=ReportedWait/properties/id"`
	End session.WaitEnd `json:"end"`
	At  time.Time       `json:"at"`
}

// One machine of the group in a report. reachable false: the home daemon cannot see its waits.
//
//contract:alerts
type ReportedMachine struct {
	Machine   string    `json:"machine" contract:"ref=daemon.MachineName"`
	CheckedAt time.Time `json:"checkedAt"`
	Reachable bool      `json:"reachable"`
}

// The body of POST /v1/alerts/report from the home daemon. A full snapshot of the open waits: a wait that is not
// in waits and not in ended is gone. A report with no waits is a heartbeat. ack is the last outcome seq that the
// daemon wrote as an event row.
//
//contract:alerts
type WaitReport struct {
	Machine  string            `json:"machine" contract:"ref=daemon.MachineName"`
	At       time.Time         `json:"at"`
	Waits    []ReportedWait    `json:"waits" contract:"maxItems=200"`
	Ended    []EndedWait       `json:"ended" contract:"maxItems=500"`
	Machines []ReportedMachine `json:"machines"`
	Ack      int64             `json:"ack,omitempty" contract:"minimum=0"`
}

// The part of AlertSettings that the reporter needs. enabled false: the daemon sends only heartbeats.
//
//contract:alerts
type ReporterSettings struct {
	Enabled     bool           `json:"enabled"`
	Requests    []AlertRequest `json:"requests" contract:"uniqueItems"`
	IncludeText bool           `json:"includeText"`
}

// The answer of POST /v1/alerts/report. everySec: the time to the next report. outcomes: the results after ack.
// cursor: the last seq of the outcomes.
//
//contract:alerts
type WaitReportAnswer struct {
	Settings ReporterSettings `json:"settings"`
	EverySec int              `json:"everySec" contract:"minimum=1"`
	Outcomes []AlertOutcome   `json:"outcomes"`
	Cursor   int64            `json:"cursor" contract:"minimum=0"`
}

// The body of the daemon route POST /v1/alerts/link. The daemon pairs with the hub as a reporter with this code.
//
//contract:alerts
type AlertsLink struct {
	// The base URL of the cloud.
	Hub string `json:"hub" contract:"minLength=1"`
	// The pairing code.
	Code string `json:"code" contract:"minLength=1"`
	// The device name.
	Name string `json:"name" contract:"minLength=1"`
}

// Values of DaemonAlerts.State.
const (
	AlertsOff       = "off"
	AlertsUnpaired  = "unpaired"
	AlertsReporting = "reporting"
	AlertsSilent    = "silent"
	AlertsRefused   = "refused"
	AlertsNotHome   = "notHome"
)

// The alert state of a daemon (DaemonInfo.alerts). off: no alerts. unpaired: no reporter credential. reporting:
// the reports go to the cloud. silent: the last reports failed. refused: the cloud refused the credential.
// notHome: this daemon is not the home.
//
//contract:alerts
type DaemonAlerts struct {
	State string `json:"state" contract:"enum=off|unpaired|reporting|silent|refused|notHome"`
	// The device id of the reporter credential.
	Device       string     `json:"device,omitempty"`
	LastReportAt *time.Time `json:"lastReportAt,omitempty"`
	// The last error, for the user.
	Error string `json:"error,omitempty"`
}

// The alert settings of the account. The defaults: enabled false, delayMin 10, requests [permission, question,
// plan, verifyQueue], includeText false.
//
//contract:alerts
type AlertSettings struct {
	Enabled bool `json:"enabled"`
	// The minutes that a wait stays open before the alert.
	DelayMin int `json:"delayMin" contract:"minimum=1 maximum=1440"`
	// The requests that make an alert.
	Requests []AlertRequest `json:"requests" contract:"uniqueItems"`
	// Put the request text in the alert. Off: the report has no text.
	IncludeText bool `json:"includeText"`
	// When the alerts went on the last time. The cloud sets it.
	OnAt *time.Time `json:"onAt,omitempty"`
}

// The body of PUT /v1/alerts/settings. An absent field does not change.
//
//contract:alerts
type AlertSettingsPatch struct {
	Enabled     *bool          `json:"enabled,omitempty"`
	DelayMin    *int           `json:"delayMin,omitempty" contract:"minimum=1 maximum=1440"`
	Requests    []AlertRequest `json:"requests,omitzero" contract:"uniqueItems"`
	IncludeText *bool          `json:"includeText,omitempty"`
}

// One kind of channel that the cloud knows, for example discord. available false: the cloud does not send to this
// kind yet.
//
//contract:alerts
type NotifierKind struct {
	Kind      string `json:"kind" contract:"pattern=^[a-z][a-z0-9-]{0,31}$"`
	Title     string `json:"title" contract:"minLength=1"`
	Available bool   `json:"available"`
	// How to get the URL, in Markdown.
	Help string `json:"help,omitempty"`
}

// One channel of the account. The cloud pauses a channel on HTTP 401, 403 or 404.
//
//contract:alerts
type AlertChannel struct {
	ID   string `json:"id" contract:"minLength=1"`
	Kind string `json:"kind" contract:"ref=NotifierKind/properties/kind"`
	Name string `json:"name" contract:"minLength=1 maxLength=80"`
	// The URL with the secret part masked. Only for display.
	Target   string     `json:"target"`
	State    string     `json:"state" contract:"enum=active|paused"`
	PausedAt *time.Time `json:"pausedAt,omitempty"`
	// The HTTP status that paused the channel.
	PausedStatus int        `json:"pausedStatus,omitempty"`
	LastSentAt   *time.Time `json:"lastSentAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
}

// The daemon that reports the waits, as the cloud knows it.
//
//contract:alerts
type AlertReporterState struct {
	Machine string `json:"machine" contract:"ref=daemon.MachineName"`
	// The device id of the reporter.
	Device       string            `json:"device" contract:"minLength=1"`
	LastReportAt time.Time         `json:"lastReportAt"`
	Machines     []ReportedMachine `json:"machines"`
}

// AlertAccessOK is the AlertsState.Access of a plan with alerts.
const AlertAccessOK = "ok"

// The answer of GET /v1/alerts. access plan: the plan of the account has no alerts. The cloud computes access. The
// app only shows it. reporter is absent before the first report.
//
//contract:alerts
type AlertsState struct {
	Access string `json:"access" contract:"enum=ok|plan"`
	// The plan of the account.
	Plan     string              `json:"plan"`
	Settings AlertSettings       `json:"settings"`
	Kinds    []NotifierKind      `json:"kinds"`
	Channels []AlertChannel      `json:"channels"`
	Reporter *AlertReporterState `json:"reporter,omitempty"`
}

// The body of POST /v1/alerts/channels. url is a secret. The cloud seals it and never sends it back.
//
//contract:alerts
type AlertChannelAdd struct {
	Kind string `json:"kind" contract:"ref=NotifierKind/properties/kind"`
	Name string `json:"name" contract:"minLength=1 maxLength=80"`
	URL  string `json:"url" contract:"minLength=1 maxLength=512"`
}

// LogValue leaves the URL out.
func (a AlertChannelAdd) LogValue() slog.Value {
	return slog.GroupValue(slog.String("kind", a.Kind), slog.String("name", a.Name))
}

// The body of a test of a URL before the add. url is a secret. The cloud does not keep it.
//
//contract:alerts
type AlertChannelTest struct {
	Kind string `json:"kind" contract:"ref=NotifierKind/properties/kind"`
	URL  string `json:"url" contract:"minLength=1 maxLength=512"`
}

// LogValue leaves the URL out.
func (t AlertChannelTest) LogValue() slog.Value {
	return slog.GroupValue(slog.String("kind", t.Kind))
}

// The result of a test message.
//
//contract:alerts
type AlertTestResult struct {
	OK bool `json:"ok"`
	// The HTTP status of the channel. Absent when the cloud got no answer.
	Status int `json:"status,omitempty"`
	// One line for the user.
	Message string `json:"message"`
}

// One send to one channel.
//
//contract:alerts
type AlertAttempt struct {
	// The channel id.
	Channel string `json:"channel"`
	// The HTTP status. 0: no answer.
	Status int       `json:"status"`
	At     time.Time `json:"at"`
}

// One wait in the history. waiting: the timer runs. held: the reporter is silent, so the cloud holds the alert.
// sent: the alert went out. skipped: no alert, reason tells why.
//
//contract:alerts
type AlertHistoryRow struct {
	// The wait id.
	Wait      string          `json:"wait" contract:"minLength=1"`
	Request   AlertRequest    `json:"request"`
	Machine   string          `json:"machine" contract:"ref=daemon.MachineName"`
	StartedAt time.Time       `json:"startedAt"`
	State     string          `json:"state" contract:"enum=waiting|held|sent|skipped"`
	Session   string          `json:"session,omitempty"`
	Repo      string          `json:"repo,omitempty"`
	Project   string          `json:"project,omitempty"`
	Item      string          `json:"item,omitempty" contract:"ref=event.Key"`
	Agent     string          `json:"agent,omitempty" contract:"ref=AlertAgent"`
	Reason    string          `json:"reason,omitempty" contract:"ref=SkipReason"`
	SentAt    *time.Time      `json:"sentAt,omitempty"`
	EndedAt   *time.Time      `json:"endedAt,omitempty"`
	EndCause  session.WaitEnd `json:"endCause,omitempty"`
	WaitedSec *int            `json:"waitedSec,omitempty" contract:"minimum=0"`
	Attempts  []AlertAttempt  `json:"attempts,omitempty"`
}

// The answer of GET /v1/alerts/history. The rows since from, the newest first.
//
//contract:alerts
type AlertHistoryPage struct {
	From time.Time         `json:"from"`
	Rows []AlertHistoryRow `json:"rows"`
}
