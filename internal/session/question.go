package session

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// The questions of the agents and the asks to a session.

// ItemReply is the item id of a question that asks for a text reply.
const ItemReply = "reply"

// QuestionFact is one open question of an item.
type QuestionFact struct {
	ID      string      `json:"id"`
	Text    string      `json:"text"`
	Items   int         `json:"items"`
	Via     QuestionVia `json:"via"`
	AskedAt string      `json:"askedAt"`
}

// QuestionKind is the kind of a RunnerQuestionItem.
type QuestionKind string

const (
	QuestionSingle QuestionKind = "single"
	QuestionMulti  QuestionKind = "multi"
	QuestionFree   QuestionKind = "free"
)

// An agent asks the user one or more questions and waits. The id is the pending request id of the runner.
//
//contract:work-order
type RunnerQuestion struct {
	ID string `json:"id" contract:"minLength=1"`
	// 1 for the first round of questions.
	Round   int                  `json:"round" contract:"minimum=1"`
	Items   []RunnerQuestionItem `json:"items" contract:"minItems=1"`
	AskedAt time.Time            `json:"askedAt"`
}

//contract:work-order
type RunnerQuestionItem struct {
	ID string `json:"id" contract:"minLength=1"`
	// A short label, for example Schema read.
	Header string `json:"header,omitempty"`
	Text   string `json:"text" contract:"maxLength=2000"`
	// Why the agent asks.
	Why     string           `json:"why,omitempty"`
	Kind    QuestionKind     `json:"kind" contract:"enum=single|multi|free"`
	Options []QuestionOption `json:"options"`
	// A free text next to the options.
	AllowsOther bool `json:"allowsOther"`
}

type QuestionOption struct {
	Label  string `json:"label" contract:"minLength=1"`
	Detail string `json:"detail,omitempty"`
}

// QuestionVia has the same values as SessionQuestion.Via in the app.
type QuestionVia string

const (
	ViaForm       QuestionVia = "form"
	ViaPermission QuestionVia = "permission"
	ViaTurn       QuestionVia = "turn"
	ViaWaiting    QuestionVia = "waiting"
)

// QuestionSource tells where the items of a question came from.
type QuestionSource string

const (
	SourceHook       QuestionSource = "hook"
	SourceScreen     QuestionSource = "screen"
	SourceTranscript QuestionSource = "transcript"
	SourceMail       QuestionSource = "mail" // an ask of an old Enhance worker; not sent
)

// QuestionApprove is for daemon questions only. Its options are Allow and Deny.
const QuestionApprove QuestionKind = "approve"

// Option labels of a QuestionApprove item.
const (
	OptionAllow = "Allow"
	OptionDeny  = "Deny"
)

// The same shape as RunnerQuestionItem (work-order.json), plus the kind approve. An approve item has the options
// Allow and Deny.
//
//contract:daemon kind:enum=single|multi|free|approve header,why,allowsOther:nodoc
type DaemonQuestionItem RunnerQuestionItem

// One open pause of a session. The fields match SessionQuestion of the app.
//
//contract:daemon
type DaemonQuestion struct {
	// Stable for one pause: form:<tool_use_id>, form:<session>:<page hash>, turn:<session>:<stateSince ms> or
	// wait:<session>:<stateSince ms>.
	ID string `json:"id" contract:"minLength=1"`
	// The DaemonSession id.
	Session string `json:"session" contract:"minLength=1"`
	// The Orca terminal handle.
	Terminal string `json:"terminal,omitempty"`
	Harness  string `json:"harness" contract:"minLength=1"`
	// The same values as SessionQuestion.Via. askReply: an ask of an old Enhance worker (before OVERSIRE-322). The
	// daemon does not send it now.
	Via   QuestionVia          `json:"via"`
	Items []DaemonQuestionItem `json:"items" contract:"minItems=1 items.ref=DaemonQuestionItem"`
	// False for waiting, and for a session with no terminal.
	Answerable bool `json:"answerable"`
	// Where the items came from. mail: an ask of an old Enhance worker. The daemon does not send it now.
	Source QuestionSource `json:"source"`
	// The start of the pause.
	AskedAt time.Time `json:"askedAt"`
	// Permissions only.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// What Keep going does with this question (approvals.json). Absent: Keep going is off, or the daemon has no
	// plan.
	KeepGoing *KeepGoingPlan `json:"keepGoing,omitempty"` // nil: Keep going is off or has no plan
}

// The answer of GET /v1/questions. With all=1 each row is a QuestionView.
//
//contract:daemon
type DaemonQuestionsPage struct {
	Questions []DaemonQuestion `json:"questions"`
}

// States of a QuestionView.
const (
	QuestionOpen     = "open"
	QuestionSending  = "sending"
	QuestionAnswered = "answered"
	QuestionRaced    = "raced" // our answer came after another one
	QuestionGone     = "gone"  // the session ended with no answer
)

// A DaemonQuestion with its state. sending: an answer is typed now. raced: the answer came after another one.
// gone: the session ended with no answer.
//
//contract:daemon id,session,terminal,harness,via,items,answerable,source,askedAt,expiresAt,keepGoing:ref=DaemonQuestion/properties/*
type QuestionView struct {
	DaemonQuestion
	State string `json:"state" contract:"enum=open|sending|answered|raced|gone"`
	// The user hid the question. The agent still waits.
	Dismissed bool `json:"dismissed"`
}

// An item of a QuestionRow. options has the labels. details has one text for each option.
//
//contract:daemon
type QuestionRowItem struct {
	ID          string       `json:"id" contract:"ref=DaemonQuestionItem/properties/id"`
	Text        string       `json:"text" contract:"ref=DaemonQuestionItem/properties/text"`
	Kind        QuestionKind `json:"kind" contract:"ref=DaemonQuestionItem/properties/kind"`
	Options     []string     `json:"options"`
	AllowsOther bool         `json:"allowsOther"`
	Header      string       `json:"header,omitempty"`
	Why         string       `json:"why,omitempty"`
	Details     []string     `json:"details,omitempty"` // one for each option
}

// One row of question.list. id is daemon:<machine>:<the id on that machine>.
//
//contract:daemon
type QuestionRow struct {
	ID      string `json:"id" contract:"minLength=1"` // daemon:<machine>:<id on the machine>
	Machine string `json:"machine" contract:"ref=MachineName"`
	Session string `json:"session" contract:"ref=DaemonQuestion/properties/session"`
	Harness string `json:"harness" contract:"ref=DaemonQuestion/properties/harness"`
	// The item key. null: not known.
	Key        *string           `json:"key" contract:"type=string|null"`
	State      string            `json:"state" contract:"ref=QuestionView/properties/state"`
	Via        QuestionVia       `json:"via" contract:"ref=DaemonQuestion/properties/via"`
	Answerable bool              `json:"answerable" contract:"ref=DaemonQuestion/properties/answerable"`
	AskedAt    time.Time         `json:"askedAt" contract:"ref=DaemonQuestion/properties/askedAt"`
	ExpiresAt  *time.Time        `json:"expiresAt,omitempty" contract:"ref=DaemonQuestion/properties/expiresAt"`
	KeepGoing  *KeepGoingPlan    `json:"keepGoing,omitempty" contract:"ref=DaemonQuestion/properties/keepGoing"`
	Items      []QuestionRowItem `json:"items"`
}

// AnswerOutcome is the result of an answer.
type AnswerOutcome string

const (
	AnswerSent            AnswerOutcome = "sent"
	AnswerAlreadyAnswered AnswerOutcome = "alreadyAnswered"
	AnswerGone            AnswerOutcome = "gone"
	AnswerError           AnswerOutcome = "error"
)

// The answer of POST /v1/questions/{id}/answer. The body of the call is a RunnerAnswer (work-order.json).
//
//contract:daemon
type DaemonAnswerResult struct {
	Result AnswerOutcome `json:"result"`
	// With error. Open set, for example form_changed.
	Code string `json:"code,omitempty"`
	// With error. Text for the user.
	Message string `json:"message,omitempty"`
}

// CodeFormChanged: the form in the terminal changed after the question was read.
const CodeFormChanged = "form_changed"

// Limits and defaults of a SessionAsk and a SessionAskReply, in characters and seconds.
const (
	MaxAskText        = 8000
	MaxAskReply       = 16000
	MaxAskScreenTail  = 8000
	DefaultAskTimeout = 180
	MaxAskTimeout     = 600
)

// AskReadOnlyLine is the line that a read-only ask adds to the text.
const AskReadOnlyLine = "Answer only. Do not change files."

// The body of POST /v1/sessions/{id}/handover (Member), for a runtime with the capability sessionHandover. The
// daemon moves the session to the view at the end of the current turn. A move to chat waits until the user quits
// the agent CLI in the terminal. HTTP 202: the move started, and the session gets the new view. HTTP 409: the
// session has ended, has no harness session yet, or moves now. HTTP 501: the runtime cannot move the session.
//
//contract:daemon
type SessionHandover struct {
	View SessionView `json:"view"`
}

// The body of POST /v1/sessions/{id}/ask (Member). The daemon sends the text to the session and waits for the end
// of the turn.
//
//contract:daemon
type SessionAsk struct {
	Text string `json:"text" contract:"minLength=1 maxLength=8000"`
	// Default 180, at most 600.
	TimeoutSec int `json:"timeoutSec,omitempty" contract:"minimum=1 maximum=600"`
	// Default true. The daemon adds one line to the text: Answer only. Do not change files.
	ReadOnly *bool `json:"readOnly,omitempty"`
}

// Check fails on an empty or long text and on a negative timeout.
func (a SessionAsk) Check() error {
	n := len([]rune(a.Text))
	switch {
	case strings.TrimSpace(a.Text) == "":
		return errors.New("text is empty")
	case n > MaxAskText:
		return fmt.Errorf("text has %d characters, the limit is %d", n, MaxAskText)
	case a.TimeoutSec < 0:
		return errors.New("timeoutSec is negative")
	}
	return nil
}

// Timeout is TimeoutSec, else the default, at most MaxAskTimeout.
func (a SessionAsk) Timeout() time.Duration {
	sec := a.TimeoutSec
	if sec <= 0 {
		sec = DefaultAskTimeout
	}
	return time.Duration(min(sec, MaxAskTimeout)) * time.Second
}

// Prompt is the text for the agent. Read-only is the default: it adds AskReadOnlyLine.
func (a SessionAsk) Prompt() string {
	if a.ReadOnly != nil && !*a.ReadOnly {
		return a.Text
	}
	return strings.TrimRight(a.Text, "\n") + "\n" + AskReadOnlyLine
}

// Values of SessionAskReply.Error. Open set.
const (
	AskBusy        = "busy"        // 409: a turn is active and the runtime takes no steering
	AskTimeout     = "timeout"     // 504
	AskBadRequest  = "badRequest"  // 400
	AskNoSession   = "noSession"   // 404
	AskUnsupported = "unsupported" // 409: the session has no input path
	AskSendFailed  = "sendFailed"  // 502
	AskGone        = "gone"        // 410: the session went away during the wait
)

// The answer of POST /v1/sessions/{id}/ask. HTTP 200 has reply. HTTP 409 (a turn is active and the session takes
// no steering) and 504 (timeout) have error and screenTail.
//
//contract:daemon
type SessionAskReply struct {
	// The last agent message of the turn.
	Reply       string     `json:"reply,omitempty" contract:"maxLength=16000"`
	TurnEndedAt *time.Time `json:"turnEndedAt,omitempty"`
	// The last lines of the screen, when the runtime has a screen.
	ScreenTail string `json:"screenTail,omitempty" contract:"maxLength=8000"`
	// With 409 and 504. Open set: busy, timeout.
	Error string `json:"error,omitempty"`
	// With error. Text for the user.
	Message string `json:"message,omitempty"`
}

// ViaAskReply is the via of an ask of an old Enhance worker. The daemon does not send it.
const ViaAskReply QuestionVia = "askReply"

// TurnQuestion gives the last paragraph of a reply whose last sentence is a question. A "?" in a code block does not count.
// The same rule as AgentSession.question(in:) in the app.
func TurnQuestion(message string) string {
	var prose []string
	code := false
	for _, line := range strings.Split(message, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			code = !code
			prose = append(prose, "")
		} else if code {
			prose = append(prose, "")
		} else {
			prose = append(prose, line)
		}
	}
	if code {
		return ""
	}
	var last string
	for _, p := range strings.Split(strings.Join(prose, "\n"), "\n\n") {
		if p = strings.TrimSpace(p); p != "" {
			last = p
		}
	}
	if last == "" {
		return ""
	}
	r := []rune(last)
	if !strings.HasSuffix(strings.TrimSpace(message), string(r[len(r)-1])) {
		return ""
	}
	if strings.HasSuffix(strings.Trim(last, "*_\"')”’ "), "?") {
		return last
	}
	return ""
}
