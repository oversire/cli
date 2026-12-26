package settings

import "time"

// The settings section notices of the home daemon. quiet: times HH:MM, empty is off.
//
//contract:notice
type NoticeSettings struct {
	CI            CINotices    `json:"ci" contract:"optional"`
	SessionDone   bool         `json:"sessionDone" contract:"optional"`
	Items         ItemNotices  `json:"items" contract:"optional"`
	Sound         NoticeSounds `json:"sound" contract:"optional"`
	Quiet         QuietHours   `json:"quiet" contract:"optional"`
	UnreadDot     bool         `json:"unreadDot" contract:"optional"`
	MutedMachines []string     `json:"mutedMachines" contract:"optional"`
}

type CINotices struct {
	Started   bool `json:"started" contract:"optional"`
	Succeeded bool `json:"succeeded" contract:"optional"`
	Failed    bool `json:"failed" contract:"optional"`
	Cancelled bool `json:"cancelled" contract:"optional"`
	Other     bool `json:"other" contract:"optional"`
	Problems  bool `json:"problems" contract:"optional"`
}

// any: each item. mine: an item that the user made or has.
//
//contract:notice
type NotifyScope struct {
	Any  bool `json:"any" contract:"optional"`
	Mine bool `json:"mine" contract:"optional"`
}

// Takes tells if the scope takes the change of an item that is mine or not.
func (s NotifyScope) Takes(mine bool) bool { return s.Any || mine && s.Mine }

// The item notices of all projects. projects.settings[P].notifications replaces it for one project.
//
//contract:notice
type ItemNotices struct {
	Mention      bool        `json:"mention" contract:"optional"`
	Comment      NotifyScope `json:"comment" contract:"optional"`
	Status       NotifyScope `json:"status" contract:"optional"`
	Added        NotifyScope `json:"added" contract:"optional"`
	Assigned     bool        `json:"assigned" contract:"optional"`
	Closed       NotifyScope `json:"closed" contract:"optional"`
	OtherFields  NotifyScope `json:"otherFields" contract:"optional"`
	Intake       bool        `json:"intake" contract:"optional"`
	AgentWaiting bool        `json:"agentWaiting" contract:"optional"`
	AgentDone    bool        `json:"agentDone" contract:"optional"`
}

type NoticeSounds struct {
	Asks  bool `json:"asks" contract:"optional"`
	Fails bool `json:"fails" contract:"optional"`
	Ready bool `json:"ready" contract:"optional"`
}

// Go-only: QuietHours are times HH:MM of the home. Empty is off.
type QuietHours struct {
	From string `json:"from" contract:"optional"`
	To   string `json:"to" contract:"optional"`
}

// Covers tells if t is in the quiet hours. The hours can cross midnight.
func (q QuietHours) Covers(t time.Time) bool {
	now := t.Format("15:04")
	switch {
	case q.From == "" || q.To == "" || q.From == q.To:
		return false
	case q.From < q.To:
		return now >= q.From && now < q.To
	}
	return now >= q.From || now < q.To
}
