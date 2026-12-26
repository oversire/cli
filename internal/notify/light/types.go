package light

// The types of contract/schema/status-light.json.

const FrameStatusLight = "statusLight"

// StatusLight is the light of the menu bar.
type StatusLight struct {
	State      string `json:"state"` // none, running, failed or passing
	Badge      string `json:"badge"` // none, hourglass, cross or check
	Pulse      bool   `json:"pulse"`
	Dot        bool   `json:"dot"`
	Problem    bool   `json:"problem"`
	VerifyWait bool   `json:"verifyWait"`
	Limit      string `json:"limit"` // empty, high or reached
	Shots      int    `json:"shots"`
	Label      string `json:"label"`
}

type StatusLightFrame struct {
	Type  string      `json:"type"`
	Light StatusLight `json:"light"`
}
