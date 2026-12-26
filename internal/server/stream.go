// Package server is the edge of the daemon for a page of the browser: the live stream and the reports of failures.
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/core/event"
)

// Signal names data that changed with no event row.
type Signal string

// The signals of stream.json.
const (
	SignalSessions  Signal = "sessions"
	SignalFeed      Signal = "feed"
	SignalStore     Signal = "store"
	SignalVerify    Signal = "verify"
	SignalFindings  Signal = "findings"
	SignalTestMap   Signal = "testmap"
	SignalRuns      Signal = "runs"
	SignalReviews   Signal = "reviews"
	SignalArtifacts Signal = "artifacts"
	SignalGroup     Signal = "group"
	SignalLooks     Signal = "looks"
)

// Signals keeps one revision for each signal. A slow client gets the newest number, so it loses no change.
type Signals struct {
	boot string // a new one at each start: the revisions start again then

	mu    sync.Mutex
	revs  map[Signal]uint64
	wakes map[chan struct{}]struct{}
}

// NewSignals makes the signals of one daemon start.
func NewSignals() *Signals {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // it does not fail
	return &Signals{boot: hex.EncodeToString(b), revs: map[Signal]uint64{}, wakes: map[chan struct{}]struct{}{}}
}

// Changed tells the streams that the data of names changed. It does not block.
func (s *Signals) Changed(names ...Signal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range names {
		s.revs[name]++
	}
	for wake := range s.wakes {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (s *Signals) revisions() map[Signal]uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.revs)
}

func (s *Signals) watch() (wake <-chan struct{}, stop func()) {
	c := make(chan struct{}, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wakes[c] = struct{}{}
	return c, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.wakes, c)
	}
}

// EventLog is the part of the event log that a stream reads.
type EventLog interface {
	Subscribe(ctx context.Context, topics []string, after int64) (<-chan event.Frame, error)
	Head(ctx context.Context) (int64, error)
	Epoch() string
}

// Stream is the live stream of GET /v1/stream.
type Stream struct {
	log     EventLog
	signals *Signals
	version string
}

// NewStream makes the stream of the daemon of version.
func NewStream(log EventLog, signals *Signals, version string) *Stream {
	return &Stream{log: log, signals: signals, version: version}
}

// Where the stream is now. The epoch names the event log. The boot changes at each start of the daemon: the
// revisions start again then.
//
//contract:stream FeedHead
type Head struct {
	Epoch string            `json:"epoch"`
	Boot  string            `json:"boot"`
	Head  int64             `json:"head" contract:"minimum=0"`
	State map[Signal]uint64 `json:"state" contract:"ref=FeedRevisions"`
}

// Head gives where the stream is now. A client that reads its data after this loses no change.
func (s *Stream) Head(ctx context.Context) (Head, error) {
	head, err := s.log.Head(ctx)
	if err != nil {
		return Head{}, fmt.Errorf("stream: read the head: %w", err)
	}
	return Head{Epoch: s.log.Epoch(), Boot: s.signals.boot, Head: head, State: s.signals.revisions()}, nil
}

// What the client reads. A new one replaces the old one. A topic is item/<KEY> (the item or its parent),
// session/<id>, project/<KEY>, machine/<name>, kind/<kind>, kind/<domain>.* or kind/*. A bad topic closes the
// socket with 1008.
//
//contract:stream
type FeedSub struct {
	Sub []string `json:"sub" contract:"maxItems=200"`
	// Start after this row. Absent: start at the head.
	After *int64 `json:"after,omitempty" contract:"minimum=0"` // nil: the head
	// The epoch of after.
	Epoch string `json:"epoch,omitempty"`
	// The client wants state frames.
	State bool `json:"state,omitempty"`
}

// The frames of the daemon.
const (
	frameHello = "hello"
	frameEvent = "event"
	frameState = "state"
	frameLive  = "live"
	frameGap   = "gap"
	framePong  = "pong"
)

// The first frame.
//
//contract:stream FeedHello
type helloFrame struct {
	T string `json:"t" contract:"const=hello"`
	// The version of the daemon.
	Version string `json:"version"`
	Head
}

// One event row that matches a topic. It holds no summary, payload or actor.
//
//contract:stream FeedEvent
type eventFrame struct {
	T       string `json:"t" contract:"const=event"`
	Seq     int64  `json:"seq" contract:"minimum=1"`
	Kind    string `json:"kind"`
	Item    string `json:"item,omitempty"`
	Parent  string `json:"parent,omitempty"`
	Project string `json:"project,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Session string `json:"session,omitempty"`
	Machine string `json:"machine,omitempty"`
	Trace   string `json:"trace,omitempty"`
}

// The new revision of each state signal that changed.
//
//contract:stream FeedState
type stateFrame struct {
	T     string            `json:"t" contract:"const=state"`
	State map[Signal]uint64 `json:"state" contract:"ref=FeedRevisions"`
}

// The client has each row up to seq.
//
//contract:stream FeedLive t:const=live
//contract:stream FeedPong t:const=pong
//contract:doc stream FeedPong The answer to ping. seq is the place of the reader of this client, not the head of the log.
type seqFrame struct {
	T   string `json:"t"`
	Seq int64  `json:"seq" contract:"minimum=0"`
}

// The client cannot get the rows after its cursor. It must read its data again. The stream continues after head.
//
//contract:stream FeedGap
type gapFrame struct {
	T    string `json:"t" contract:"const=gap"`
	Head int64  `json:"head" contract:"minimum=0"`
}

const (
	maxTopics    = 200
	clientQueue  = 16
	writeTimeout = 10 * time.Second
	idleTimeout  = 90 * time.Second // a client pings, so a dead one ends
	stateWait    = 100 * time.Millisecond
	maxReason    = 123 // the most bytes of the text of a close frame
)

// Client is one socket of the stream. Make it with NewClient.
type Client struct {
	out  chan []byte
	full chan struct{}
	once sync.Once
}

// NewClient makes a client with an empty queue.
func NewClient() *Client {
	return &Client{out: make(chan []byte, clientQueue), full: make(chan struct{})}
}

// Send queues a message for this client only: a JSON object with a type, as a notice. False: the queue is full,
// and the socket closes.
func (c *Client) Send(msg []byte) bool {
	select {
	case <-c.full:
		return false
	default:
	}
	select {
	case c.out <- append([]byte(`{"t":"client",`), msg[1:]...):
		return true
	default:
		c.once.Do(func() { close(c.full) })
		return false
	}
}

// socket is one run of Serve. Only the writer goroutine uses the fields after pings.
type socket struct {
	stream *Stream
	conn   *websocket.Conn
	subs   chan FeedSub
	pings  chan struct{}

	frames <-chan event.Frame // nil with no topic
	stop   context.CancelFunc // ends the subscription
	place  int64              // the client has each row of its topics up to this seq
	live   bool               // the client got live after the last start or gap
	state  bool               // the client wants state frames
	seen   map[Signal]uint64  // the revisions that the client has
}

// Serve runs the protocol until the socket or ctx ends. One goroutine reads and this one writes. onText gets each
// message of the type client.
func (s *Stream) Serve(ctx context.Context, conn *websocket.Conn, c *Client, onText func([]byte)) error {
	ctx, cancel := context.WithCancel(ctx)
	wake, unwatch := s.signals.watch()
	defer unwatch()
	l := &socket{stream: s, conn: conn, subs: make(chan FeedSub), pings: make(chan struct{}, 1), stop: func() {}}
	head, err := s.Head(ctx)
	if err == nil {
		l.place, l.seen = head.Head, maps.Clone(head.State)
		err = l.send(ctx, helloFrame{T: frameHello, Version: s.version, Head: head})
	}
	if err != nil {
		cancel()
		_ = conn.Close(websocket.StatusInternalError, "the stream does not start")
		return err
	}
	read, done := make(chan error, 1), make(chan struct{})
	go func() { // ends with ctx or the socket
		defer close(done)
		read <- l.read(ctx, onText)
	}()
	err = l.write(ctx, c, wake, read)
	cancel()
	<-done
	l.stop()
	return err
}

// read takes the messages of the client until the socket ends.
func (l *socket) read(ctx context.Context, onText func([]byte)) error {
	for {
		rctx, done := context.WithTimeout(ctx, idleTimeout)
		typ, data, err := l.conn.Read(rctx)
		done()
		switch {
		case err != nil:
			return fmt.Errorf("stream: read: %w", err)
		case typ != websocket.MessageText:
			continue
		case string(data) == "ping":
			select {
			case l.pings <- struct{}{}:
			default: // a pong waits
			}
			continue
		}
		var m struct {
			Type string `json:"type"`
			FeedSub
		}
		if err := json.Unmarshal(data, &m); err != nil {
			return l.refuse("the message is not JSON of the stream")
		}
		if m.Type != "" {
			onText(data)
			continue
		}
		select {
		case l.subs <- m.FeedSub:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// write sends each frame until the socket ends.
func (l *socket) write(ctx context.Context, c *Client, wake <-chan struct{}, read <-chan error) error {
	var due <-chan time.Time // set when a state frame waits
	for {
		var err error
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err = <-read:
			return err
		case <-c.full:
			return l.conn.Close(websocket.StatusTryAgainLater, "too many messages wait")
		case msg := <-c.out:
			err = l.text(ctx, msg)
		case sub := <-l.subs:
			err = l.subscribe(ctx, sub)
		case f, ok := <-l.frames:
			if !ok {
				return l.conn.Close(websocket.StatusInternalError, "the event log fails")
			}
			err = l.event(ctx, f)
		case <-l.pings:
			err = l.pong(ctx)
		case <-wake:
			if due == nil {
				due = time.After(stateWait)
			}
		case <-due:
			due, err = nil, l.sendState(ctx)
		}
		if err != nil {
			return err
		}
	}
}

// subscribe replaces the topics. A cursor of a different event log gives a gap.
func (l *socket) subscribe(ctx context.Context, sub FeedSub) error {
	l.stop()
	l.frames, l.stop, l.live, l.state = nil, func() {}, false, sub.State
	if len(sub.Sub) > maxTopics {
		return l.refuse(fmt.Sprintf("more than %d topics", maxTopics))
	}
	head, err := l.stream.log.Head(ctx)
	if err != nil {
		return fmt.Errorf("stream: read the head: %w", err)
	}
	l.place = head
	switch {
	case sub.Epoch != "" && sub.Epoch != l.stream.log.Epoch():
		if err := l.send(ctx, gapFrame{T: frameGap, Head: head}); err != nil {
			return err
		}
	case sub.After != nil:
		l.place = *sub.After
	}
	if len(sub.Sub) > 0 {
		sctx, cancel := context.WithCancel(ctx)
		frames, err := l.stream.log.Subscribe(sctx, sub.Sub, l.place)
		if err != nil {
			cancel()
			return l.refuse(err.Error())
		}
		l.frames, l.stop = frames, cancel
	}
	return l.sendState(ctx)
}

// event sends one frame of the subscription.
func (l *socket) event(ctx context.Context, f event.Frame) error {
	l.place = f.Seq
	switch f.Type {
	case event.FrameGap:
		l.live = false
		return l.send(ctx, gapFrame{T: frameGap, Head: f.Seq})
	case event.FrameLive:
		if l.live {
			return nil // only the place moves
		}
		l.live = true
		return l.send(ctx, seqFrame{T: frameLive, Seq: f.Seq})
	}
	r := f.Row
	return l.send(ctx, eventFrame{T: frameEvent, Seq: r.Seq, Kind: r.Kind, Item: r.Item, Parent: r.Parent,
		Project: r.Project, Repo: r.Repo, Session: r.Session, Machine: r.Machine, Trace: r.Trace})
}

// pong gives the place of this client. With no topic, that is the head.
func (l *socket) pong(ctx context.Context) error {
	if l.frames == nil {
		head, err := l.stream.log.Head(ctx)
		if err != nil {
			return fmt.Errorf("stream: read the head: %w", err)
		}
		l.place = head
	}
	return l.send(ctx, seqFrame{T: framePong, Seq: l.place})
}

// sendState sends each revision that changed, in one frame.
func (l *socket) sendState(ctx context.Context) error {
	changed := l.stream.signals.revisions()
	maps.DeleteFunc(changed, func(name Signal, rev uint64) bool { return l.seen[name] == rev })
	if !l.state || len(changed) == 0 {
		return nil
	}
	maps.Copy(l.seen, changed)
	return l.send(ctx, stateFrame{T: frameState, State: changed})
}

func (l *socket) send(ctx context.Context, frame any) error {
	b, err := json.Marshal(frame)
	if err != nil {
		return fmt.Errorf("stream: encode a frame: %w", err)
	}
	return l.text(ctx, b)
}

func (l *socket) text(ctx context.Context, b []byte) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	if err := l.conn.Write(ctx, websocket.MessageText, b); err != nil {
		return fmt.Errorf("stream: write: %w", err)
	}
	return nil
}

// refuse closes the socket because of a bad message. why goes to the client.
func (l *socket) refuse(why string) error {
	if len(why) > maxReason {
		why = why[:maxReason]
	}
	if err := l.conn.Close(websocket.StatusPolicyViolation, why); err != nil {
		return fmt.Errorf("stream: close: %w", err)
	}
	return fmt.Errorf("stream: %s", why)
}
