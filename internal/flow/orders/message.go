package orders

import "github.com/oversire/cli/internal/session"

// A summary of the local allow list. The hub shows it. The runner checks the full list.
//
//contract:runner
type AllowSummary struct {
	Runtimes []string `json:"runtimes" contract:"items.ref=refs.ProviderID"`
	// The number of repos or workspaces in the list.
	Repos  int      `json:"repos" contract:"minimum=0"`
	Agents []string `json:"agents"`
}

// Runner to hub, first after each connect.
type Hello struct {
	// The runner version.
	Version string `json:"version"`
	// The x-oversire-schema number of work-order.json that the runner knows.
	Contract int `json:"contract"`
	// The AgentRuntime provider ids that the runner hosts.
	Runtimes []string `json:"runtimes" contract:"items.ref=refs.ProviderID"`
	// For example darwin/arm64.
	OS    string        `json:"os,omitempty"`
	Allow *AllowSummary `json:"allow,omitempty"`
}

// Runner to hub: the runner has the order and starts it.
type Ack struct {
	Order string `json:"order" contract:"minLength=1"`
}

type ResultState string

const (
	ResultDone    ResultState = "done"
	ResultFailed  ResultState = "failed"
	ResultExpired ResultState = "expired"
)

// Runner to hub: the end of an order.
type Result struct {
	Order  string                   `json:"order" contract:"minLength=1"`
	State  ResultState              `json:"state"`
	Result *session.WorkOrderResult `json:"result,omitempty"`
}

// Runner to hub: the new state of a session of the oversire runtime. The runner sends it on each change of state,
// summary or permission prompt.
type Session struct {
	Session session.RunnerSession `json:"session"`
}

// Hub to runner: the hello is accepted.
type Welcome struct {
	Device string `json:"device"`
	// The newest work-order schema number of the hub.
	Contract int `json:"contract"`
}

// Hub to runner: the hello is refused. The hub then closes the socket.
type Refused struct {
	Reason string `json:"reason"`
	// The schema numbers that the hub accepts.
	Contracts []int `json:"contracts"`
}

// Hub to runner: an order to do. The hub sends it again after a reconnect until the runner acks it.
type Order struct {
	Order WorkOrder `json:"order" contract:"ref=work-order.WorkOrder"`
}

// Hub to runner: a newer runner exists. The runner checks its release feed.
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

// Runner to hub: the changed paths of the worktree of a sessionStart order, after each turn. Only when the set
// changes. Only paths, never file text.
type Paths struct {
	// The sessionStart order.
	Order string               `json:"order" contract:"minLength=1"`
	Paths session.ChangedPaths `json:"paths" contract:"ref=store.ChangedPaths"`
}

func (Paths) Type() string { return "paths" }
