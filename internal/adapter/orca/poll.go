package orca

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	vorca "github.com/trebi-ai/agent-visor/backend/orca"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

// PollEvery is how often a text-only view reads the screen.
const PollEvery = time.Second

// pollFailures in a row end the view.
const pollFailures = 5

// The Orca error codes of a terminal that is gone.
var goneTerminal = []string{"terminal_not_found", "terminal_handle_stale"} //nolint:gochecknoglobals // a list that no one writes

// PollReason tells the user why the view is text only.
const PollReason = "Orca does not let the daemon pair by itself. The view is text only."

// Poll is the text-only view of one Orca terminal: `orca terminal read --screen` and `orca terminal send`.
type Poll struct {
	o        *Orca
	terminal string
	every    time.Duration
	reason   string

	writeMu sync.Mutex // the keys go in order
}

// Terminal opens the view of an Orca session: live when Orca is paired, else text only. A session with no handle is found by its pane key.
func (o *Orca) Terminal(ctx context.Context, s session.DaemonSession) (runtime.Source, error) {
	h := s.Terminal
	if h == "" {
		ts, err := o.terminals(ctx)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(ts, func(t vorca.Terminal) bool { return t.PaneKey() == s.ID && !t.Orphaned })
		if i < 0 {
			return nil, runtime.ErrNoView
		}
		h = ts[i].Handle
	}
	if o.pairing != nil && o.pairing.Live(ctx) {
		return newLive(o.pairing, h), nil
	}
	return &Poll{o: o, terminal: h, every: PollEvery, reason: o.pollReason()}, nil
}

// Chat: an Orca session has a terminal.
func (o *Orca) Chat(context.Context, session.DaemonSession) (runtime.TurnSource, error) {
	return nil, runtime.ErrNoView
}

// StreamState tells if the views are live. With no pairing store, they are text only.
func (o *Orca) StreamState() session.RuntimeStream {
	if o.pairing == nil {
		return session.RuntimeStream{State: session.StreamTextOnly, Reason: PollReason}
	}
	return o.pairing.State(context.Background())
}

func (o *Orca) pollReason() string {
	if o.pairing == nil {
		return PollReason
	}
	return o.pairing.State(context.Background()).Reason
}

// RetryStream dials the paired Orca again.
func (o *Orca) RetryStream(ctx context.Context) {
	if o.pairing != nil {
		o.pairing.Retry(ctx)
	}
}

// PairStream keeps a runtime pairing link from Orca › Settings.
func (o *Orca) PairStream(ctx context.Context, link string) error {
	if o.pairing == nil {
		return errors.New("This daemon cannot keep an Orca pairing.") //nolint:staticcheck // a person reads the text
	}
	return o.pairing.Pair(ctx, link)
}

// UnpairStream forgets the pairing.
func (o *Orca) UnpairStream(ctx context.Context) {
	if o.pairing != nil {
		o.pairing.Unpair(ctx)
	}
}

func (p *Poll) Caps() runtime.Caps {
	return runtime.Caps{Source: session.SourcePoll, Writable: true, Reason: p.reason}
}

func (p *Poll) Control(context.Context, *runtime.Viewport) error { return runtime.ErrNoView }

func (p *Poll) Attach(ctx context.Context, _ runtime.Viewport) (runtime.Snapshot, <-chan runtime.Chunk, error) {
	first, err := p.read(ctx)
	if err != nil {
		return runtime.Snapshot{}, nil, err
	}
	out := make(chan runtime.Chunk)
	go p.loop(ctx, first, out)
	return first, out, nil
}

func (p *Poll) loop(ctx context.Context, last runtime.Snapshot, out chan<- runtime.Chunk) {
	defer close(out)
	t := time.NewTicker(p.every)
	defer t.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		snap, err := p.read(ctx)
		var c runtime.Chunk
		switch {
		case ctx.Err() != nil:
			return
		case gone(err):
			c = runtime.Chunk{Ended: "exited"}
		case err != nil:
			if failures++; failures < pollFailures {
				continue
			}
			c = runtime.Chunk{Ended: "closed"}
		case bytes.Equal(snap.Data, last.Data):
			failures = 0
			continue
		default:
			failures, last = 0, snap
			c = runtime.Chunk{Repaint: &snap}
		}
		select {
		case out <- c:
		case <-ctx.Done():
			return
		}
		if c.Ended != "" {
			return
		}
	}
}

func gone(err error) bool {
	var e *Error
	return errors.As(err, &e) && slices.Contains(goneTerminal, e.Code)
}

// read gives the screen as a repaint: home, clear, then the rows. The size is the rows and the widest row.
func (p *Poll) read(ctx context.Context) (runtime.Snapshot, error) {
	var r struct {
		Terminal struct {
			Tail []string `json:"tail"`
		} `json:"terminal"`
	}
	if err := p.o.callInto(ctx, 10*time.Second, &r, "terminal", "read", "--terminal", p.terminal, "--screen"); err != nil {
		return runtime.Snapshot{}, err
	}
	var b strings.Builder
	b.WriteString("\x1b[H\x1b[2J")
	cols := 0
	for i, row := range r.Terminal.Tail {
		if i > 0 {
			b.WriteString("\r\n")
		}
		row = strings.ReplaceAll(row, " ", " ")
		b.WriteString(row)
		cols = max(cols, utf8.RuneCountInString(row))
	}
	return runtime.Snapshot{Data: []byte(b.String()), Size: runtime.Viewport{Cols: cols, Rows: len(r.Terminal.Tail)}}, nil
}

// Write types the keys. Return is --enter and Ctrl+C is --interrupt; other bytes go as text.
func (p *Poll) Write(ctx context.Context, in []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	for _, k := range splitKeys(in) {
		args := []string{"terminal", "send", "--terminal", p.terminal}
		if k.text != "" {
			args = append(args, "--text="+k.text) // a value that starts with -- needs the = form
		}
		if k.flag != "" {
			args = append(args, k.flag)
		}
		if _, err := p.o.call(ctx, 10*time.Second, args...); err != nil {
			return err
		}
	}
	return nil
}

// key is one send call: text, then an optional --enter or --interrupt.
type key struct{ text, flag string }

// splitKeys cuts the input at each Return and Ctrl+C. A NUL cannot go in an argument, so it is dropped.
func splitKeys(in []byte) []key {
	var out []key
	var text []byte
	for _, b := range in {
		switch b {
		case '\r':
			out = append(out, key{string(text), "--enter"})
			text = text[:0]
		case 0x03:
			if len(text) > 0 {
				out = append(out, key{text: string(text)})
				text = text[:0]
			}
			out = append(out, key{flag: "--interrupt"})
		case 0:
		default:
			text = append(text, b)
		}
	}
	if len(text) > 0 {
		out = append(out, key{text: string(text)})
	}
	return out
}
