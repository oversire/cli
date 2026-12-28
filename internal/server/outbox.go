package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/usage"
)

const (
	outboxBatch = 200
	outboxIdle  = 30 * time.Second
	outboxMin   = 2 * time.Second
	outboxMax   = 5 * time.Minute
)

// OutboxHome tells where the home daemon is (fleet.Roster). self is true when this daemon is home, or has no other home.
type OutboxHome interface {
	HomeEndpoint() (base, token string, self bool)
}

// Doer sends one HTTP request (*http.Client).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// EventOutbox sends the rows of a member to POST /v1/events of the home, at least once, in seq order, with backoff.
// The home drops a repeat by its id. The at time stays the time of the event. Then it sends the usage rows and the
// span rows.
type EventOutbox struct {
	events *usage.Events
	home   OutboxHome
	http   Doer
	log    *slog.Logger
	poke   chan struct{}
	plain  bool // the home refuses trace and cause: an old daemon
}

func NewEventOutbox(events *usage.Events, home OutboxHome, client Doer, log *slog.Logger) *EventOutbox {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	if log == nil {
		log = slog.Default()
	}
	o := &EventOutbox{events: events, home: home, http: client, log: log, poke: make(chan struct{}, 1)}
	rows := events.Usage()
	rows.QueueWhen(o.Member)
	events.Log().OnRows(func([]event.Row) { o.Poke() })
	rows.SubscribeUsage(func([]usage.TokenUsage) { o.Poke() })
	rows.SubscribeSpans(func([]usage.AgentSpan) { o.Poke() })
	return o
}

// Member is true when this daemon is not home: its new rows go to the outbox.
func (o *EventOutbox) Member() bool {
	_, _, self := o.home.HomeEndpoint()
	return !self
}

func (o *EventOutbox) Poke() {
	select {
	case o.poke <- struct{}{}:
	default:
	}
}

// Run sends the outbox after each new row and every 30 s. A failure waits 2 s, then twice as long each time, at most 5 min.
func (o *EventOutbox) Run(ctx context.Context) error {
	wait := outboxMin
	for {
		next := outboxIdle
		if _, err := o.Flush(ctx); err != nil {
			o.log.Debug("events: outbox", "err", err, "retry", wait) //nolint:sloglint // the line stays as it was
			next, wait = wait, min(wait*2, outboxMax)
		} else {
			wait = outboxMin
		}
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-o.poke:
			t.Stop()
		case <-t.C:
		}
	}
}

// Flush sends the pending event rows, then the usage rows, then the span rows, until the outboxes are empty.
// On the home it clears them: the rows are home already. The count includes the usage rows and the span rows.
func (o *EventOutbox) Flush(ctx context.Context) (int, error) {
	base, token, self := o.home.HomeEndpoint()
	if self {
		return 0, o.events.ClearOutbox(ctx)
	}
	sent, err := o.sendEvents(ctx, base, token)
	if err != nil {
		return sent, err
	}
	for {
		rows, last, err := o.events.Usage().UsageOutbox(ctx, usage.MaxUsageAppend)
		if err != nil {
			return sent, err
		}
		if len(rows) == 0 {
			break
		}
		if err := o.postUsage(ctx, base, token, rows); err != nil {
			return sent, err
		}
		if err := o.events.Usage().SentUsage(ctx, last); err != nil {
			return sent, err
		}
		sent += len(rows)
	}
	for {
		rows, last, err := o.events.Usage().SpanOutbox(ctx, usage.MaxSpanAppend)
		if err != nil || len(rows) == 0 {
			return sent, err
		}
		if err := o.send(ctx, base+"/v1/spans/rows", token, usage.AgentSpanAppend{Rows: rows}); err != nil {
			return sent, err
		}
		if err := o.events.Usage().SentSpans(ctx, last); err != nil {
			return sent, err
		}
		sent += len(rows)
	}
}

// sendEvents sends the pending event rows and counts them.
func (o *EventOutbox) sendEvents(ctx context.Context, base, token string) (int, error) {
	sent := 0
	for {
		rows, err := o.events.Log().Uplink(ctx, outboxBatch)
		if err != nil {
			return sent, err
		}
		if len(rows) == 0 {
			return sent, nil
		}
		if err := o.post(ctx, base, token, rows); err != nil {
			return sent, err
		}
		if err := o.events.Log().UplinkTo(ctx, rows[len(rows)-1].Seq); err != nil {
			return sent, err
		}
		sent += len(rows)
	}
}

// post sends the event rows. An old home refuses the unknown fields trace and cause with 400, so the rows go
// again without them.
func (o *EventOutbox) post(ctx context.Context, base, token string, rows []event.Row) error {
	body := event.EventAppend{Events: make([]event.Draft, len(rows))}
	traced := false
	for i, r := range event.Records(rows) {
		d := r.EventDraft
		if o.plain {
			d.Trace, d.Cause = "", ""
		}
		traced = traced || d.Trace != "" || d.Cause != ""
		body.Events[i] = d
	}
	err := o.send(ctx, base+"/v1/events", token, body)
	var refused *refusal
	if !traced || !errors.As(err, &refused) || refused.status != http.StatusBadRequest {
		return err
	}
	for i := range body.Events {
		body.Events[i].Trace, body.Events[i].Cause = "", ""
	}
	err = o.send(ctx, base+"/v1/events", token, body)
	o.plain = err == nil
	return err
}

func (o *EventOutbox) postUsage(ctx context.Context, base, token string, rows []usage.TokenUsage) error {
	return o.send(ctx, base+"/v1/usage/rows", token, usage.TokenUsageAppend{Rows: rows})
}

// refusal is an answer of the home that is not 2xx.
type refusal struct {
	status int
	text   []byte
}

func (r *refusal) Error() string {
	return fmt.Sprintf("events: the home answered %d %s", r.status, r.text)
}

func (o *EventOutbox) send(ctx context.Context, url, token string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := o.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return &refusal{resp.StatusCode, bytes.TrimSpace(msg)}
	}
	return nil
}
