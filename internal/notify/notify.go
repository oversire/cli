// Package notify holds what the notices and the status light know about a client of the daemon.
package notify

// Viewer is the rights of who sees a notice and presses its buttons.
type Viewer struct {
	ReadOnly bool // a browser that reads and answers
	Loopback bool // on the home machine
}

// Screen is a client that told what it can show.
type Screen struct {
	ID      uint64
	Notices bool
	Stream  bool // a page on /v1/stream: it takes no status light
	Viewer  Viewer
}

// FrameClient is the type of a ClientState.
const FrameClient = "client"

// The message of a client on GET /v1/connect. A page sends it on GET /v1/stream. notices: the client can show a
// notice now. links: the client takes openRoute. idle: the seconds since the last input of the user.
//
//contract:notice
type ClientState struct {
	Type    string `json:"type" contract:"const=client"`
	Notices bool   `json:"notices"`
	Links   bool   `json:"links"`
	Idle    int    `json:"idle" contract:"minimum=0"`
}

// The body of POST /v1/handoff and the answer of GET /v1/handoff/{id}: a text that the shim gives to a page. The
// daemon keeps it in memory for one read or 10 minutes.
//
//contract:notice
type Handoff struct {
	Text string `json:"text" contract:"maxLength=65536"`
}

//contract:notice
type HandoffRef struct {
	ID string `json:"id" contract:"minLength=1"`
}
