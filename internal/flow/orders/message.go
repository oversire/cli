package orders

import "github.com/oversire/cli/internal/session"

type AllowSummary struct {
	Runtimes []string `json:"runtimes"`
	Repos    int      `json:"repos"`
	Agents   []string `json:"agents"`
}

type Hello struct {
	Version  string        `json:"version"`
	Contract int           `json:"contract"`
	Runtimes []string      `json:"runtimes"`
	OS       string        `json:"os,omitempty"`
	Allow    *AllowSummary `json:"allow,omitempty"`
}

type Ack struct {
	Order string `json:"order"`
}

type ResultState string

const (
	ResultDone    ResultState = "done"
	ResultFailed  ResultState = "failed"
	ResultExpired ResultState = "expired"
)

type Result struct {
	Order  string                   `json:"order"`
	State  ResultState              `json:"state"`
	Result *session.WorkOrderResult `json:"result,omitempty"`
}

// Session is the new state of one session of the oversire runtime.
type Session struct {
	Session session.RunnerSession `json:"session"`
}

type Welcome struct {
	Device   string `json:"device"`
	Contract int    `json:"contract"`
}

type Refused struct {
	Reason    string `json:"reason"`
	Contracts []int  `json:"contracts"`
}

type Order struct {
	Order WorkOrder `json:"order"`
}

type Update struct {
	Version string `json:"version"`
}

func (Hello) Type() string   { return "hello" }
func (Ack) Type() string     { return "ack" }
func (Result) Type() string  { return "result" }
func (Session) Type() string { return "session" }
func (Welcome) Type() string { return "welcome" }
func (Refused) Type() string { return "refused" }
func (Order) Type() string   { return "order" }
func (Update) Type() string  { return "update" }

// DecodeMessage reads one message. A type that the runner does not know gives Unknown.
func DecodeMessage(data []byte) (session.Message, error) {
	kind, body, err := session.SplitType(data)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "hello":
		return session.DecodeAs[Hello](body)
	case "ack":
		return session.DecodeAs[Ack](body)
	case "result":
		return session.DecodeAs[Result](body)
	case "session":
		return session.DecodeAs[Session](body)
	case "welcome":
		return session.DecodeAs[Welcome](body)
	case "refused":
		return session.DecodeAs[Refused](body)
	case "order":
		return session.DecodeAs[Order](body)
	case "update":
		return session.DecodeAs[Update](body)
	case "paths":
		return session.DecodeAs[Paths](body)
	}
	return session.Unknown{Kind: kind}, nil
}

// Paths is the changed paths of the worktree of one sessionStart order.
type Paths struct {
	Order string               `json:"order"`
	Paths session.ChangedPaths `json:"paths"`
}

func (Paths) Type() string { return "paths" }
