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
