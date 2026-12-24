package wire

// WebAccess is the level of a browser.
type WebAccess string

const (
	WebAnswer WebAccess = "answer" // reads each page, answers questions and permission prompts
	WebFull   WebAccess = "full"   // all but the setup of machines and tokens
)
