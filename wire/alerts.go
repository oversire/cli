package wire

import (
	"log/slog"
	"time"
)

// AlertRequest is the kind of request that a wait shows (alerts.json). Open set.
type AlertRequest string

const (
	AlertPermission   AlertRequest = "permission"
	AlertQuestion     AlertRequest = "question"
	AlertPlan         AlertRequest = "plan"
	AlertTurnQuestion AlertRequest = "turnQuestion"
	AlertVerifyQueue  AlertRequest = "verifyQueue"
)

// AlertRequests are the kinds that a client can set.
var AlertRequests = []AlertRequest{AlertPermission, AlertQuestion, AlertPlan, AlertTurnQuestion, AlertVerifyQueue}

// WaitEnd tells what ended a wait (alerts.json).
type WaitEnd string

const (
	EndAnswer     WaitEnd = "answer"
	EndPrompt     WaitEnd = "prompt"
	EndAgent      WaitEnd = "agent"
	EndSessionEnd WaitEnd = "sessionEnd"
	EndGone       WaitEnd = "gone"
)

// ReportedWait is one open wait in a report. Text is set only when the settings ask for it.
type ReportedWait struct {
	ID        string       `json:"id"`
	Session   string       `json:"session"`
	Machine   string       `json:"machine"`
	Request   AlertRequest `json:"request"`
	StartedAt time.Time    `json:"startedAt"`
	Repo      string       `json:"repo,omitempty"`
	Project   string       `json:"project,omitempty"`
	Item      string       `json:"item,omitempty"`
	Agent     string       `json:"agent,omitempty"`
	Text      string       `json:"text,omitempty"`
	Link      string       `json:"link,omitempty"`
}

// EndedWait is one wait that ended since the last report.
type EndedWait struct {
	ID  string    `json:"id"`
	End WaitEnd   `json:"end"`
	At  time.Time `json:"at"`
}

// ReportedMachine is one machine in a report. CheckedAt is the last good check of its sessions.
type ReportedMachine struct {
	Machine   string    `json:"machine"`
	CheckedAt time.Time `json:"checkedAt"`
	Reachable bool      `json:"reachable"`
}

// WaitReport is the body of POST /v1/alerts/report on the hub: a full snapshot of the open waits.
type WaitReport struct {
	Machine  string            `json:"machine"`
	At       time.Time         `json:"at"`
	Waits    []ReportedWait    `json:"waits"`
	Ended    []EndedWait       `json:"ended"`
	Machines []ReportedMachine `json:"machines"`
	Ack      int64             `json:"ack,omitempty"`
}

// ReporterSettings is the part of the alert settings that the reporter needs.
type ReporterSettings struct {
	Enabled     bool           `json:"enabled"`
	Requests    []AlertRequest `json:"requests"`
	IncludeText bool           `json:"includeText"`
}

// Values of AlertOutcome.Kind.
const (
	OutcomeSent          = "sent"
	OutcomeSkipped       = "skipped"
	OutcomeChannelPaused = "channelPaused"
)

// AlertOutcome is one result of the hub. The home daemon writes one event row for each.
type AlertOutcome struct {
	Seq         int64        `json:"seq"`
	At          time.Time    `json:"at"`
	Kind        string       `json:"kind"`
	Wait        string       `json:"wait,omitempty"`
	Request     AlertRequest `json:"request,omitempty"`
	Machine     string       `json:"machine,omitempty"`
	Session     string       `json:"session,omitempty"`
	Repo        string       `json:"repo,omitempty"`
	Item        string       `json:"item,omitempty"`
	Reason      string       `json:"reason,omitempty"`
	WaitedSec   int          `json:"waitedSec,omitempty"`
	DelayMin    int          `json:"delayMin,omitempty"`
	Channels    int          `json:"channels,omitempty"`
	Channel     string       `json:"channel,omitempty"`
	ChannelKind string       `json:"channelKind,omitempty"`
	ChannelName string       `json:"channelName,omitempty"`
	Status      int          `json:"status,omitempty"`
}

// WaitReportAnswer is the answer of POST /v1/alerts/report. EverySec is the time to the next report.
type WaitReportAnswer struct {
	Settings ReporterSettings `json:"settings"`
	EverySec int              `json:"everySec"`
	Outcomes []AlertOutcome   `json:"outcomes"`
	Cursor   int64            `json:"cursor"`
}

// AlertsLink is the body of POST /v1/alerts/link: a pairing code of the hub for the home daemon.
type AlertsLink struct {
	Hub  string `json:"hub"`
	Code string `json:"code"`
	Name string `json:"name"`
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

// DaemonAlerts is the cloud alert state of a daemon (DaemonInfo.Alerts).
type DaemonAlerts struct {
	State        string     `json:"state"`
	Device       string     `json:"device,omitempty"`
	LastReportAt *time.Time `json:"lastReportAt,omitempty"`
	Error        string     `json:"error,omitempty"`
}

// Values of PairResult.Role.
const (
	DeviceRoleClient   = "client"
	DeviceRoleRunner   = "runner"
	DeviceRoleReporter = "reporter"
)

// CloudLoginResult is the data of the app action cloud.login (account.json). It holds no token. Role is empty for an old relay.
type CloudLoginResult struct {
	URL    string `json:"url"`
	Device string `json:"device"`
	Role   string `json:"role,omitempty"`
}

// PairResult is the answer of POST /pair on the hub (account.json). The token shows only once.
type PairResult struct {
	Token     string `json:"token"`
	DeviceID  string `json:"deviceId"`
	Role      string `json:"role"`
	Account   string `json:"account"`
	HookRoute string `json:"hookRoute"`
}

// WhoAmI is the answer of GET /v1/whoami on the hub (account.json). An old relay sends only deviceId.
type WhoAmI struct {
	DeviceID  string `json:"deviceId"`
	Role      string `json:"role,omitempty"`
	Account   string `json:"account,omitempty"`
	HookRoute string `json:"hookRoute,omitempty"`
}

// CloudHandover is the sign-in that the app gives to the home daemon, PUT /v1/cloud/account (account.json).
type CloudHandover struct {
	Hub    string `json:"hub"`
	Device string `json:"device"`
	Token  string `json:"token"`
	On     bool   `json:"on"`
}

// LogValue leaves the token out.
func (h CloudHandover) LogValue() slog.Value {
	return slog.GroupValue(slog.String("hub", h.Hub), slog.String("device", h.Device), slog.Bool("on", h.On))
}

// CloudHandoverAnswer tells what the daemon did with the sign-in of the app.
type CloudHandoverAnswer struct {
	Taken     bool `json:"taken"`
	SignedOut bool `json:"signedOut"` // a person signed this device out on the daemon
}

// AlertSettings are the alert settings of the account (alerts.json).
type AlertSettings struct {
	Enabled     bool           `json:"enabled"`
	DelayMin    int            `json:"delayMin"`
	Requests    []AlertRequest `json:"requests"`
	IncludeText bool           `json:"includeText"`
	OnAt        *time.Time     `json:"onAt,omitempty"`
}

// AlertSettingsPatch is the body of PUT /v1/alerts/settings on the hub. An absent field does not change.
type AlertSettingsPatch struct {
	Enabled     *bool          `json:"enabled,omitempty"`
	DelayMin    *int           `json:"delayMin,omitempty"`
	Requests    []AlertRequest `json:"requests,omitzero"`
	IncludeText *bool          `json:"includeText,omitempty"`
}

// NotifierKind is one kind of channel that the cloud knows.
type NotifierKind struct {
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Available bool   `json:"available"`
	Help      string `json:"help,omitempty"`
}

// AlertChannel is one channel of the account. Target is the URL with the secret part masked.
type AlertChannel struct {
	ID           string     `json:"id"`
	Kind         string     `json:"kind"`
	Name         string     `json:"name"`
	Target       string     `json:"target"`
	State        string     `json:"state"`
	PausedAt     *time.Time `json:"pausedAt,omitempty"`
	PausedStatus int        `json:"pausedStatus,omitempty"`
	LastSentAt   *time.Time `json:"lastSentAt,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
}

// AlertReporterState is the daemon that reports the waits, as the cloud knows it.
type AlertReporterState struct {
	Machine      string            `json:"machine"`
	Device       string            `json:"device"`
	LastReportAt time.Time         `json:"lastReportAt"`
	Machines     []ReportedMachine `json:"machines"`
}

// AlertAccessOK is the AlertsState.Access of a plan with alerts.
const AlertAccessOK = "ok"

// AlertsState is the answer of GET /v1/alerts on the hub. Reporter is nil before the first report.
type AlertsState struct {
	Access   string              `json:"access"`
	Plan     string              `json:"plan"`
	Settings AlertSettings       `json:"settings"`
	Kinds    []NotifierKind      `json:"kinds"`
	Channels []AlertChannel      `json:"channels"`
	Reporter *AlertReporterState `json:"reporter,omitempty"`
}

// AlertChannelAdd is the body of POST /v1/alerts/channels on the hub. URL is a secret.
type AlertChannelAdd struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// LogValue leaves the URL out.
func (a AlertChannelAdd) LogValue() slog.Value {
	return slog.GroupValue(slog.String("kind", a.Kind), slog.String("name", a.Name))
}

// AlertChannelTest is the body of a test of a URL before the add. URL is a secret.
type AlertChannelTest struct {
	Kind string `json:"kind"`
	URL  string `json:"url"`
}

// LogValue leaves the URL out.
func (t AlertChannelTest) LogValue() slog.Value {
	return slog.GroupValue(slog.String("kind", t.Kind))
}

// AlertTestResult is the result of a test message. Status is 0 when the channel gave no answer.
type AlertTestResult struct {
	OK      bool   `json:"ok"`
	Status  int    `json:"status,omitempty"`
	Message string `json:"message"`
}

// AlertAttempt is one send to one channel.
type AlertAttempt struct {
	Channel string    `json:"channel"`
	Status  int       `json:"status"`
	At      time.Time `json:"at"`
}

// AlertHistoryRow is one wait in the history.
type AlertHistoryRow struct {
	Wait      string         `json:"wait"`
	Request   AlertRequest   `json:"request"`
	Machine   string         `json:"machine"`
	StartedAt time.Time      `json:"startedAt"`
	State     string         `json:"state"`
	Session   string         `json:"session,omitempty"`
	Repo      string         `json:"repo,omitempty"`
	Project   string         `json:"project,omitempty"`
	Item      string         `json:"item,omitempty"`
	Agent     string         `json:"agent,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	SentAt    *time.Time     `json:"sentAt,omitempty"`
	EndedAt   *time.Time     `json:"endedAt,omitempty"`
	EndCause  WaitEnd        `json:"endCause,omitempty"`
	WaitedSec *int           `json:"waitedSec,omitempty"`
	Attempts  []AlertAttempt `json:"attempts,omitempty"`
}

// AlertHistoryPage is the answer of GET /v1/alerts/history: the rows since From, the newest first.
type AlertHistoryPage struct {
	From time.Time         `json:"from"`
	Rows []AlertHistoryRow `json:"rows"`
}
