package wire

import "time"

// LogLine is one record of the daemon log (logs.json LogLine). It holds no secret.
type LogLine struct {
	At      time.Time         `json:"at"`
	Level   string            `json:"level"` // debug, info, warn or error
	Message string            `json:"message"`
	Attrs   map[string]string `json:"attrs,omitempty"`
}

// LogsPage is the answer of GET /v1/logs. Lines has the oldest first.
type LogsPage struct {
	Lines []LogLine `json:"lines"`
	Level string    `json:"level"`           // the level that the daemon writes
	Fixed bool      `json:"fixed,omitempty"` // OVERSIRE_LOG_LEVEL is set, so it wins over the setting
	More  bool      `json:"more,omitempty"`  // there are older lines
}

// LogsSettings is the body of PUT /v1/logs/settings.
type LogsSettings struct {
	Level string `json:"level"` // debug or info
}
