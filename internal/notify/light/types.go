package light

// The types of contract/schema/status-light.json.

const FrameStatusLight = "statusLight"

// Go-only: StatusLight is the light of the menu bar.
//
//contract:status-light
type StatusLight struct {
	State string `json:"state" contract:"enum=none|running|failed|passing"` // none, running, failed or passing
	Badge string `json:"badge" contract:"enum=none|hourglass|cross|check"`  // none, hourglass, cross or check
	Pulse bool   `json:"pulse"`
	// Something waits for the user.
	Dot     bool `json:"dot"`
	Problem bool `json:"problem"`
	// A test run waits more than 2 minutes.
	VerifyWait bool   `json:"verifyWait"`
	Limit      string `json:"limit" contract:"enum=|high|reached"` // empty, high or reached
	// The pictures of the snap basket. 0 shows nothing.
	Shots int `json:"shots" contract:"minimum=0"`
	// The tooltip after "OverSire, ".
	Label string `json:"label"`
}

//contract:status-light
type StatusLightFrame struct {
	Type  string      `json:"type" contract:"const=statusLight"`
	Light StatusLight `json:"light"`
}
