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
