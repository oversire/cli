package server

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// The flow rules of one viewer.
const (
	maxInFlight   = 512 << 10 // binary bytes that the client did not ack
	lagReset      = 5 * time.Second
	maxTurnsFrame = 64 << 10
	termPingEvery = 30 * time.Second
	termReadLimit = 1 << 20 // a large paste
)

// clientFrame is one client frame for the main loop. Exactly one field is set.
type clientFrame struct {
	input []byte          // binary input frame
	msg   session.Message // JSON frame, never an ack
}

// viewer is one WebSocket on the stream of one session.
type viewer struct {
	conn     *websocket.Conn
	session  string
	leases   *sizeLeases
	now      func() time.Time
	readOnly bool // a browser that can only read: no input, no size, no send, no interrupt

	sent    uint64 // binary bytes sent; only the main loop writes it
	acked   atomic.Uint64
	ackSeen chan struct{}            // a new ack came
	holder  chan session.LeaseHolder // the newest holder only
	frames  chan clientFrame         // client frames in socket order
	failed  chan error               // the read loop stopped
}

func newViewer(conn *websocket.Conn, id string, leases *sizeLeases, now func() time.Time) *viewer {
	return &viewer{
		conn: conn, session: id, leases: leases, now: now,
		ackSeen: make(chan struct{}, 1), holder: make(chan session.LeaseHolder, 1),
		frames: make(chan clientFrame, 64), failed: make(chan error, 1),
	}
}

func (v *viewer) leaseChanged(h session.LeaseHolder) {
	for {
		select {
		case v.holder <- h:
			return
		default:
			select {
			case <-v.holder:
			default:
			}
		}
	}
}

func (v *viewer) send(ctx context.Context, m session.Message) error {
	b, err := session.Encode(m)
	if err != nil {
		return err
	}
	wctx, done := context.WithTimeout(ctx, writeTimeout)
	defer done()
	return v.conn.Write(wctx, websocket.MessageText, b)
}

func (v *viewer) sendBinary(ctx context.Context, op session.StreamOp, data []byte) error {
	v.sent += uint64(len(data))
	wctx, done := context.WithTimeout(ctx, writeTimeout)
	defer done()
	return v.conn.Write(wctx, websocket.MessageBinary, session.EncodeBinary(op, v.sent, data))
}

func (v *viewer) fail(ctx context.Context, code, msg string) {
	_ = v.send(ctx, session.StreamError{Code: code, Message: msg})
}

// readLoop sends the frames of the client to the main loop. Acks go to acked at once.
func (v *viewer) readLoop(ctx context.Context) {
	for {
		typ, data, err := v.conn.Read(ctx)
		if err != nil {
			v.failed <- err
			return
		}
		if typ == websocket.MessageBinary {
			op, _, p, err := session.DecodeBinary(data)
			if err != nil || op != session.OpInput {
				v.fail(ctx, "badFrame", "The daemon takes only input in a binary frame.")
				continue
			}
			select {
			case v.frames <- clientFrame{input: p}:
			case <-ctx.Done():
				return
			}
			continue
		}
		m, err := session.DecodeClientFrame(data)
		if err != nil {
			v.fail(ctx, "badFrame", err.Error())
			continue
		}
		if a, ok := m.(session.StreamAck); ok {
			if a.Seq > v.acked.Load() {
				v.acked.Store(a.Seq)
			}
			select {
			case v.ackSeen <- struct{}{}:
			default:
			}
			continue
		}
		select {
		case v.frames <- clientFrame{msg: m}:
		case <-ctx.Done():
			return
		}
	}
}

// pinger ends a socket that does not answer.
func pinger(ctx context.Context, conn *websocket.Conn, cancel func()) {
	t := time.NewTicker(termPingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, done := context.WithTimeout(ctx, writeTimeout)
			err := conn.Ping(pctx)
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

func (v *viewer) inFlight() uint64 { return v.sent - min(v.acked.Load(), v.sent) }

const readOnlyReason = "This browser can only read and answer."

// termView is a terminal view of a viewer and the flow state of its client.
type termView struct {
	*viewer
	src      runtime.Source
	size     runtime.Viewport
	caps     runtime.Caps
	chunks   <-chan runtime.Chunk
	stop     context.CancelFunc // ends the current attach
	pausedAt time.Time          // zero while the client keeps up
	stale    bool               // the queue was dropped: attach again when the client catches up
}

// terminal serves a terminal view until the terminal ends or the client goes.
func (v *viewer) terminal(ctx context.Context, src runtime.Source, size runtime.Viewport) error {
	t := &termView{viewer: v, src: src, size: size, caps: src.Caps()}
	if v.readOnly {
		t.caps.Writable, t.caps.Resizable, t.caps.Reason = false, false, readOnlyReason
	}
	snap, chunks, stop, err := t.attach(ctx)
	if err != nil {
		v.fail(ctx, "sourceFailed", err.Error())
		return err
	}
	t.chunks, t.stop = chunks, stop
	defer func() { t.stop() }()
	if err := v.send(ctx, session.StreamAttached{Source: t.caps.Source, Cols: snap.Size.Cols, Rows: snap.Size.Rows,
		Writable: t.caps.Writable, Resizable: t.caps.Resizable, Reason: t.caps.Reason}); err != nil {
		return err
	}
	if err := v.sendBinary(ctx, session.OpSnapshot, snap.Data); err != nil {
		return err
	}
	v.leases.join(v.session, v)
	defer func() {
		if v.leases.leave(v.session, v) {
			_ = src.Control(context.WithoutCancel(ctx), nil)
		}
	}()
	return t.serve(ctx)
}

func (t *termView) attach(ctx context.Context) (runtime.Snapshot, <-chan runtime.Chunk, context.CancelFunc, error) {
	actx, cancel := context.WithCancel(ctx)
	snap, chunks, err := t.src.Attach(actx, t.size)
	if err != nil {
		cancel()
		return runtime.Snapshot{}, nil, nil, err
	}
	return snap, chunks, cancel, nil
}

func (t *termView) serve(ctx context.Context) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		in := t.next()
		if t.stale && t.inFlight() < maxInFlight {
			if err := t.reattach(ctx); err != nil {
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-t.failed:
			return err
		case <-t.ackSeen:
		case h := <-t.holder:
			if err := t.send(ctx, session.StreamLease{Holder: h}); err != nil {
				return err
			}
		case <-tick.C:
			t.checkLag(ctx)
		case f := <-t.frames:
			if f.msg == nil {
				t.terminalInput(ctx, t.src, t.caps, f.input)
			} else {
				t.terminalFrame(ctx, t.src, t.caps, f.msg)
			}
		case c, ok := <-in:
			if done, err := t.output(ctx, c, ok); done {
				return err
			}
		}
	}
}

// next gives the chunks of the source, or nil while the client is behind.
func (t *termView) next() <-chan runtime.Chunk {
	if t.inFlight() < maxInFlight && !t.stale {
		t.pausedAt = time.Time{}
		return t.chunks
	}
	if t.pausedAt.IsZero() {
		t.pausedAt = t.now()
	}
	return nil
}

func (t *termView) reattach(ctx context.Context) error {
	t.stop()
	snap, chunks, stop, err := t.attach(ctx)
	t.chunks, t.stop = chunks, stop
	if err != nil {
		t.fail(ctx, "sourceFailed", err.Error())
		return err
	}
	t.stale = false
	return t.sendBinary(ctx, session.OpSnapshot, snap.Data)
}

// checkLag drops the queue of a client that stays behind, and ends an idle size lease.
func (t *termView) checkLag(ctx context.Context) {
	if !t.pausedAt.IsZero() && !t.stale && t.now().Sub(t.pausedAt) >= lagReset {
		t.stale = true
		t.stop()
	}
	if t.leases.expired(t.session, t.viewer) {
		_ = t.src.Control(ctx, nil)
	}
}

// output passes one chunk to the client. done says that the view ends.
func (t *termView) output(ctx context.Context, c runtime.Chunk, ok bool) (done bool, err error) {
	if !ok {
		if ctx.Err() != nil {
			return true, nil
		}
		return true, t.end(ctx, "closed")
	}
	if err := t.chunk(ctx, c); err != nil {
		return true, err
	}
	if c.Ended != "" {
		return true, t.end(ctx, c.Ended)
	}
	return false, nil
}

func (v *viewer) chunk(ctx context.Context, c runtime.Chunk) error {
	switch {
	case c.Output != nil:
		return v.sendBinary(ctx, session.OpOutput, c.Output)
	case c.Repaint != nil:
		return v.sendBinary(ctx, session.OpSnapshot, c.Repaint.Data)
	case c.Resized != nil:
		return v.send(ctx, session.StreamResized{Cols: c.Resized.Cols, Rows: c.Resized.Rows})
	case c.TakeBack:
		v.leases.takeBack(v.session)
	}
	return nil
}

func (v *viewer) terminalInput(ctx context.Context, src runtime.Source, caps runtime.Caps, p []byte) {
	if !caps.Writable {
		v.fail(ctx, "notWritable", "This view cannot type into the terminal.")
		return
	}
	v.leases.touch(v.session, v)
	if err := src.Write(ctx, p); err != nil {
		v.fail(ctx, "sourceFailed", err.Error())
	}
}

func (v *viewer) terminalFrame(ctx context.Context, src runtime.Source, caps runtime.Caps, m session.Message) {
	switch f := m.(type) {
	case session.StreamControl:
		if !caps.Resizable {
			v.fail(ctx, "notResizable", "This source cannot change the size of the terminal.")
			return
		}
		if err := src.Control(ctx, &runtime.Viewport{Cols: f.Cols, Rows: f.Rows}); err != nil {
			v.fail(ctx, "sourceFailed", err.Error())
			return
		}
		v.leases.take(v.session, v)
	case session.StreamRelease:
		if v.leases.release(v.session, v) {
			if err := src.Control(ctx, nil); err != nil {
				v.fail(ctx, "sourceFailed", err.Error())
			}
		}
	case session.StreamSend:
		if !caps.Writable {
			v.fail(ctx, "notWritable", "This view cannot type into the terminal.")
			return
		}
		if err := src.Write(ctx, []byte(f.Text)); err != nil {
			v.fail(ctx, "sourceFailed", err.Error())
		}
	case session.StreamInterrupt:
		if !caps.Writable {
			v.fail(ctx, "notWritable", "This view cannot type into the terminal.")
			return
		}
		if err := src.Write(ctx, []byte{0x03}); err != nil {
			v.fail(ctx, "sourceFailed", err.Error())
		}
	default:
		v.fail(ctx, "badFrame", "The daemon does not take a "+m.Type()+" frame now.")
	}
}

// chat serves a chat view until the session ends or the client goes.
func (v *viewer) chat(ctx context.Context, src runtime.TurnSource, after int) error {
	history, live, err := src.Turns(ctx, after)
	if err != nil {
		v.fail(ctx, "sourceFailed", err.Error())
		return err
	}
	attached := session.StreamAttached{Source: session.SourceWire, Writable: !v.readOnly}
	if v.readOnly {
		attached.Reason = readOnlyReason
	}
	if err := v.send(ctx, attached); err != nil {
		return err
	}
	for _, f := range turnFrames(history) {
		if err := v.send(ctx, f); err != nil {
			return err
		}
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-v.failed:
			return err
		case cf := <-v.frames:
			v.chatFrame(ctx, src, cf)
		case t, ok := <-live:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return v.end(ctx, "exited")
			}
			if err := v.send(ctx, session.StreamTurns{From: t.Seq, To: t.Seq, Turns: []session.SessionTurn{t}}); err != nil {
				return err
			}
		}
	}
}

func (v *viewer) chatFrame(ctx context.Context, src runtime.TurnSource, cf clientFrame) {
	if cf.msg == nil {
		v.fail(ctx, "notWritable", "The chat view takes text in a send frame.")
		return
	}
	if v.readOnly {
		v.fail(ctx, "notWritable", readOnlyReason)
		return
	}
	var err error
	switch f := cf.msg.(type) {
	case session.StreamSend:
		err = src.Send(ctx, f.Text)
	case session.StreamInterrupt:
		err = src.Interrupt(ctx)
	default:
		v.fail(ctx, "badFrame", "The chat view takes only send and interrupt frames.")
		return
	}
	if err != nil {
		v.fail(ctx, "sourceFailed", err.Error())
	}
}

func (v *viewer) end(ctx context.Context, reason string) error {
	_ = v.send(ctx, session.StreamEnded{Reason: reason})
	return v.conn.Close(websocket.StatusNormalClosure, reason)
}

// turnFrames splits turns into frames of at most maxTurnsFrame bytes of JSON. A larger turn goes alone.
func turnFrames(turns []session.SessionTurn) []session.StreamTurns {
	var out []session.StreamTurns
	var cur []session.SessionTurn
	size := 0
	const overhead = 64 // {"type":"turns","from":…,"to":…,"turns":[]}
	flush := func() {
		if len(cur) > 0 {
			out = append(out, session.StreamTurns{From: cur[0].Seq, To: cur[len(cur)-1].Seq, Turns: cur})
			cur, size = nil, 0
		}
	}
	for _, t := range turns {
		b, _ := json.Marshal(t)
		if len(cur) > 0 && overhead+size+len(b)+1 > maxTurnsFrame {
			flush()
		}
		cur = append(cur, t)
		size += len(b) + 1
	}
	flush()
	return out
}
