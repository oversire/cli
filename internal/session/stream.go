package session

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	"github.com/oversire/cli/internal/core/app"
)

// The live session stream: GET /v1/sessions/{id}/stream. Contract: session-stream.json.
// The JSON frames are Messages: Encode writes them with their type field.

// Message is one RunnerMessage on the hub channel, or one JSON frame of the session stream.
type Message interface{ Type() string }

// Unknown is a message type that this runner does not know. The runner ignores it.
type Unknown struct{ Kind string }

func (u Unknown) Type() string { return u.Kind }

// Encode writes m with its type field.
func Encode(m Message) ([]byte, error) {
	if _, ok := m.(Unknown); ok {
		return nil, fmt.Errorf("wire: cannot encode an unknown message")
	}
	body, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, err
	}
	fields["type"], _ = json.Marshal(m.Type())
	return json.Marshal(fields)
}

// terminal: the bytes of a terminal. chat: the turns of a session that has no terminal (oversire runtime).
//
//contract:session-stream
type StreamView string

const (
	ViewTerminal StreamView = "terminal"
	ViewChat     StreamView = "chat"
)

// stream: live bytes from the runtime. poll: the daemon reads the screen as text each 1 s (no color, not
// resizable). wire: turns from the agent-wire events (chat view).
//
//contract:session-stream
type StreamSource string

const (
	SourceStream StreamSource = "stream"
	SourcePoll   StreamSource = "poll"
	SourceWire   StreamSource = "wire"
)

// Who sets the size of the terminal. you: this viewer. other: another viewer. desktop: the runtime UI (Orca).
// none: nobody, the size of the runtime UI applies.
//
//contract:session-stream
type LeaseHolder string

const (
	HolderYou     LeaseHolder = "you"
	HolderOther   LeaseHolder = "other"
	HolderDesktop LeaseHolder = "desktop"
	HolderNone    LeaseHolder = "none"
)

//contract:session-stream
type TurnRole string

const (
	RoleUser      TurnRole = "user"
	RoleAssistant TurnRole = "assistant"
	RoleTool      TurnRole = "tool"
	RoleSystem    TurnRole = "system"
)

type ToolStatus string

const (
	ToolRunning ToolStatus = "running"
	ToolDone    ToolStatus = "done"
	ToolFailed  ToolStatus = "failed"
)

// The tool call of a tool turn.
//
//contract:session-stream
type TurnTool struct {
	Name   string     `json:"name" contract:"minLength=1"`
	Status ToolStatus `json:"status"`
	// The tool input, clipped to 200 characters.
	Input string `json:"input,omitempty" contract:"maxLength=200"`
	// The start of the result, clipped to 2000 characters.
	Summary string `json:"summary,omitempty" contract:"maxLength=2000"`
}

// TurnOrigin tells who wrote a user turn. Empty means user.
type TurnOrigin string

const (
	OriginUser     TurnOrigin = "user"
	OriginOverseer TurnOrigin = "overseer"
	OriginSystem   TurnOrigin = "system" // the restart text of the daemon
)

// One turn of the chat view. seq starts at 1 for each session and goes up by 1. A tool turn that changes state
// comes again with the same seq.
//
//contract:session-stream
type SessionTurn struct {
	Seq  int       `json:"seq" contract:"minimum=1"`
	Role TurnRole  `json:"role"`
	At   time.Time `json:"at" contract:"format=date-time"`
	// Markdown. Empty for a tool turn.
	Text string    `json:"text"`
	Tool *TurnTool `json:"tool,omitempty"`
	// Who wrote a user turn. user: a person (the default). overseer: an overseer agent. system: the restart text
	// of the daemon.
	Origin TurnOrigin `json:"origin,omitempty"`
}

// The answer of GET /v1/sessions/{id}/turns?after=&limit= on the daemon, with Member access. The turns after seq,
// oldest first. more: true when the daemon cut the page at limit.
//
//contract:session-stream
type SessionTurnsPage struct {
	Turns []SessionTurn `json:"turns"`
	More  bool          `json:"more"`
}

// Client frames.

// The first frame. cols and rows: the size of the view, for a later control. after: the chat view sends the last
// turn seq that it has.
type StreamAttach struct {
	View  StreamView `json:"view"`
	Cols  int        `json:"cols,omitempty" contract:"minimum=1"`
	Rows  int        `json:"rows,omitempty" contract:"minimum=1"`
	After *int       `json:"after,omitempty" contract:"minimum=0"`
}

// The client drew all the binary data up to seq.
type StreamAck struct {
	Seq uint64 `json:"seq" contract:"minimum=0"`
}

// Take control: the terminal gets this size. Send it again when the view changes size.
type StreamControl struct {
	Cols int `json:"cols" contract:"minimum=1"`
	Rows int `json:"rows" contract:"minimum=1"`
}

// Give back the size to the runtime UI.
type StreamRelease struct{}

// Text for the agent. The chat view uses it. It goes the same path as a sessionSend order.
type StreamSend struct {
	Text string `json:"text" contract:"minLength=1"`
}

// Stop the current turn of the agent. The session stays open. A terminal view gets Ctrl+C.
type StreamInterrupt struct{}

// Daemon frames.

// The answer to attach. reason: why the source is poll, text for the user.
type StreamAttached struct {
	Source StreamSource `json:"source"`
	Cols   int          `json:"cols" contract:"minimum=0"`
	Rows   int          `json:"rows" contract:"minimum=0"`
	// The client can send input.
	Writable bool `json:"writable"`
	// The client can take control of the size.
	Resizable bool   `json:"resizable"`
	Title     string `json:"title,omitempty"`
	Reason    string `json:"reason,omitempty"` // why the source is poll
}

// The terminal has a new size. A snapshot comes next.
type StreamResized struct {
	Cols int `json:"cols" contract:"minimum=1"`
	Rows int `json:"rows" contract:"minimum=1"`
}

// The size holder changed.
type StreamLease struct {
	Holder LeaseHolder `json:"holder"`
}

// Turns of the chat view, from seq from to seq to. One frame has at most 64 KB of JSON.
type StreamTurns struct {
	From  int           `json:"from" contract:"minimum=1"`
	To    int           `json:"to" contract:"minimum=1"`
	Turns []SessionTurn `json:"turns"`
}

// The session or its terminal ended. The daemon closes the socket next. reason: exited, removed or closed. Open
// set.
type StreamEnded struct {
	Reason string `json:"reason" contract:"minLength=1"`
}

// A frame failed. code: badFrame, notWritable, notResizable, sourceFailed. Open set. message: text for the user.
type StreamError struct {
	Code    string `json:"code" contract:"minLength=1"`
	Message string `json:"message"`
}

func (StreamAttach) Type() string    { return "attach" }
func (StreamAck) Type() string       { return "ack" }
func (StreamControl) Type() string   { return "control" }
func (StreamRelease) Type() string   { return "release" }
func (StreamSend) Type() string      { return "send" }
func (StreamInterrupt) Type() string { return "interrupt" }
func (StreamAttached) Type() string  { return "attached" }
func (StreamResized) Type() string   { return "resized" }
func (StreamLease) Type() string     { return "lease" }
func (StreamTurns) Type() string     { return "turns" }
func (StreamEnded) Type() string     { return "ended" }
func (StreamError) Type() string     { return "error" }

// DecodeClientFrame reads one JSON frame from a client. An unknown type is an error.
func DecodeClientFrame(data []byte) (Message, error) {
	kind, body, err := SplitType(data)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "attach":
		return DecodeAs[StreamAttach](body)
	case "ack":
		return DecodeAs[StreamAck](body)
	case "control":
		return DecodeAs[StreamControl](body)
	case "release":
		return DecodeAs[StreamRelease](body)
	case "send":
		return DecodeAs[StreamSend](body)
	case "interrupt":
		return DecodeAs[StreamInterrupt](body)
	}
	return nil, fmt.Errorf("wire: unknown frame type %q", kind)
}

// DecodeDaemonFrame reads one JSON frame from a daemon. An unknown type gives Unknown.
func DecodeDaemonFrame(data []byte) (Message, error) {
	kind, body, err := SplitType(data)
	if err != nil {
		return nil, err
	}
	switch kind {
	case "attached":
		return DecodeAs[StreamAttached](body)
	case "resized":
		return DecodeAs[StreamResized](body)
	case "lease":
		return DecodeAs[StreamLease](body)
	case "turns":
		return DecodeAs[StreamTurns](body)
	case "ended":
		return DecodeAs[StreamEnded](body)
	case "error":
		return DecodeAs[StreamError](body)
	}
	return Unknown{Kind: kind}, nil
}

// SplitType gives the type field of a JSON message and the message without it.
func SplitType(data []byte) (string, []byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return "", nil, err
	}
	var kind string
	if err := json.Unmarshal(fields["type"], &kind); err != nil {
		return "", nil, fmt.Errorf("wire: message has no type")
	}
	delete(fields, "type")
	body, err := json.Marshal(fields)
	return kind, body, err
}

// Binary frames: op (1 byte) | seq (8 bytes, big endian) | data.

type StreamOp byte

const (
	OpSnapshot StreamOp = 1
	OpOutput   StreamOp = 2
	OpInput    StreamOp = 3
)

const binaryHeader = 9

// EncodeBinary gives one binary frame.
func EncodeBinary(op StreamOp, seq uint64, data []byte) []byte {
	out := make([]byte, binaryHeader+len(data))
	out[0] = byte(op)
	binary.BigEndian.PutUint64(out[1:binaryHeader], seq)
	copy(out[binaryHeader:], data)
	return out
}

// DecodeBinary splits one binary frame. data shares the memory of b.
func DecodeBinary(b []byte) (op StreamOp, seq uint64, data []byte, err error) {
	if len(b) < binaryHeader {
		return 0, 0, nil, fmt.Errorf("wire: binary frame of %d bytes", len(b))
	}
	op = StreamOp(b[0])
	if op < OpSnapshot || op > OpInput {
		return 0, 0, nil, fmt.Errorf("wire: unknown binary op %d", op)
	}
	return op, binary.BigEndian.Uint64(b[1:binaryHeader]), b[binaryHeader:], nil
}

// DecodeAs reads the body of one message of the type T.
func DecodeAs[T Message](body []byte) (Message, error) {
	var v T
	if err := app.Decode(body, &v); err != nil {
		return nil, fmt.Errorf("wire: %s: %w", v.Type(), err)
	}
	return v, nil
}
