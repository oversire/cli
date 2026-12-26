package session

// The history of a session. Contract: session-digest.json.

// Digest sources (SessionDigest.source). A value that the runner does not know stays as it is.
const (
	DigestFromFile   = "file"
	DigestFromRunner = "runner"
)

// How much of the history a reader keeps. A missing field takes its default.
//
//contract:session-digest
type HistoryBudget struct {
	// The number of earlier turns, before the last ones.
	Earlier *int `json:"earlier,omitempty" contract:"minimum=0 default=12"`
	// The number of last turns with the full agent text.
	Full *int `json:"full,omitempty" contract:"minimum=0 default=3"`
	// The maximum length of the agent text of one last turn. The reader keeps the end of the text.
	MaxChars *int `json:"maxChars,omitempty" contract:"minimum=1 default=4000"`
}

// The defaults of HistoryBudget.
const (
	DefaultEarlier  = 12
	DefaultFull     = 3
	DefaultMaxChars = 4000
)

// Values gives the budget with the defaults for the missing fields. A nil budget gives all defaults.
func (b *HistoryBudget) Values() (earlier, full, maxChars int) {
	earlier, full, maxChars = DefaultEarlier, DefaultFull, DefaultMaxChars
	if b == nil {
		return
	}
	if b.Earlier != nil {
		earlier = *b.Earlier
	}
	if b.Full != nil {
		full = *b.Full
	}
	if b.MaxChars != nil {
		maxChars = *b.MaxChars
	}
	return
}

// NewHistoryBudget sets all three fields.
func NewHistoryBudget(earlier, full, maxChars int) HistoryBudget {
	return HistoryBudget{Earlier: &earlier, Full: &full, MaxChars: &maxChars}
}

//contract:session-digest
type EarlierTurn struct {
	// The first 120 characters of the human prompt.
	Prompt string `json:"prompt" contract:"maxLength=120"`
	// The first 700 characters of the last text block of the agent in the turn.
	Closing string `json:"closing" contract:"maxLength=700"`
	// The developer stopped the turn. Missing means false.
	Interrupted bool `json:"interrupted,omitempty"`
}

//contract:session-digest
type LastTurn struct {
	// The first 1500 characters of the human prompt.
	Prompt string `json:"prompt" contract:"maxLength=1500"`
	// The text blocks of the agent, joined with an empty line. Tool input and output are left out.
	Text string `json:"text"`
	// The number of tool calls in the turn.
	Tools int `json:"tools" contract:"minimum=0"`
	// The developer stopped the turn. Missing means false.
	Interrupted bool `json:"interrupted,omitempty"`
}

// A turn is a human prompt and the agent output until the next human prompt. The reader skips meta lines,
// sidechain lines, compaction summaries, tool results and notices (a prompt that starts with '<', but not
// '<pasted'). A prompt that starts with '[Request interrupted' marks the turn before it. A turn without agent text
// is left out.
//
//contract:session-digest
type SessionDigest struct {
	// The agent-wire harness name, for example claude.
	Harness string `json:"harness" contract:"minLength=1"`
	// The harness session id.
	SessionID string `json:"sessionId" contract:"minLength=1"`
	// Where the digest comes from. A reader that does not know a value keeps it.
	Source string `json:"source" contract:"enum=file|orca-terminal|runner"`
	// The number of turns in the session.
	Turns int `json:"turns" contract:"minimum=0"`
	// The earlier turns, oldest first.
	Earlier []EarlierTurn `json:"earlier"`
	// The last turns, oldest first.
	Last []LastTurn `json:"last"`
	// The reader left out turns or cut the text of a last turn.
	Truncated bool `json:"truncated"`
}

// Read the history of a session as a SessionDigest. A runner that does not know the op fails the order.
//
//contract:work-order
type HistoryPayload struct {
	Session SessionRef     `json:"session" contract:"ref=refs.SessionRef"`
	Budget  *HistoryBudget `json:"budget,omitempty"`
}

func (HistoryPayload) Op() Op { return OpSessionHistory }
