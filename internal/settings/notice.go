package settings

import "time"

// NoticeSettings is the settings section notices.
type NoticeSettings struct {
	CI            CINotices    `json:"ci"`
	SessionDone   bool         `json:"sessionDone"`
	Items         ItemNotices  `json:"items"`
	Sound         NoticeSounds `json:"sound"`
	Quiet         QuietHours   `json:"quiet"`
	UnreadDot     bool         `json:"unreadDot"`
	MutedMachines []string     `json:"mutedMachines"`
}

type CINotices struct {
	Started   bool `json:"started"`
	Succeeded bool `json:"succeeded"`
	Failed    bool `json:"failed"`
	Cancelled bool `json:"cancelled"`
	Other     bool `json:"other"`
	Problems  bool `json:"problems"`
}

type NotifyScope struct {
	Any  bool `json:"any"`
	Mine bool `json:"mine"`
}

// Takes tells if the scope takes the change of an item that is mine or not.
func (s NotifyScope) Takes(mine bool) bool { return s.Any || mine && s.Mine }

type ItemNotices struct {
	Mention      bool        `json:"mention"`
	Comment      NotifyScope `json:"comment"`
	Status       NotifyScope `json:"status"`
	Added        NotifyScope `json:"added"`
	Assigned     bool        `json:"assigned"`
	Closed       NotifyScope `json:"closed"`
	OtherFields  NotifyScope `json:"otherFields"`
	Intake       bool        `json:"intake"`
	AgentWaiting bool        `json:"agentWaiting"`
	AgentDone    bool        `json:"agentDone"`
}

type NoticeSounds struct {
	Asks  bool `json:"asks"`
	Fails bool `json:"fails"`
	Ready bool `json:"ready"`
}

// QuietHours are times HH:MM of the home. Empty is off.
type QuietHours struct {
	From string `json:"from"`
	To   string `json:"to"`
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
