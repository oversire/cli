package agentaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/fleet"
)

const (
	outboxMin  = 2 * time.Second
	outboxMax  = 5 * time.Minute
	afterEdit  = 2 * time.Second // the wait after a change of the snapshot
	reportPath = "/v1/agent-accounts/report"
)

// Home tells where the home daemon is (*fleet.Roster). self is true on home, without a group and with a cloud home.
type Home interface {
	HomeEndpoint() (base, token string, self bool)
}

// Outbox sends the snapshot of the book to home and gives the page of home to the book. It has no queue:
// each send takes the newest snapshot.
type Outbox struct {
	book   *Book
	ledger *Ledger
	home   Home
	remote fleet.Remote
	log    *slog.Logger
	after  func(time.Duration) <-chan time.Time
}

// NewOutbox makes the sender. The calls of remote need a time limit.
func NewOutbox(book *Book, ledger *Ledger, home Home, remote fleet.Remote, log *slog.Logger) *Outbox {
	if log == nil {
		log = slog.Default()
	}
	return &Outbox{book: book, ledger: ledger, home: home, remote: remote, log: log, after: time.After}
}

// Flush sends the snapshot once. On home it merges in process.
func (o *Outbox) Flush(ctx context.Context) error {
	r := o.book.Report()
	base, token, self := o.home.HomeEndpoint()
	if self {
		page, err := o.ledger.Merge(ctx, r)
		o.book.UsePage(page)
		return err
	}
	page, err := o.post(ctx, base, token, r)
	if err != nil {
		return err
	}
	o.book.UsePage(page)
	return nil
}

// Run sends 2 s after a change and every PollEvery. A failure waits 2 s, then twice as long each time, at most
// 5 min. A change during that wait does not send: the next try takes the newest snapshot.
func (o *Outbox) Run(ctx context.Context) error {
	retry := outboxMin
	for {
		wait, idle := PollEvery, true
		if err := o.Flush(ctx); err != nil {
			o.log.DebugContext(ctx, "agentaccount: outbox", "err", err, "retry", retry)
			wait, idle, retry = retry, false, min(retry*2, outboxMax)
		} else {
			retry = outboxMin
		}
		timer := o.after(wait)
	wait:
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-timer:
				break wait
			case <-o.book.Changed():
				if idle {
					timer, idle = o.after(afterEdit), false
				}
			}
		}
	}
}

func (o *Outbox) post(ctx context.Context, base, token string, r agent.AgentAccountReport) (agent.AgentAccountsPage, error) {
	var page agent.AgentAccountsPage
	// The raw answer: a 2xx answer with no body leaves it empty, and that is not a page.
	var raw json.RawMessage
	err := o.remote.Do(ctx, "POST", base+reportPath, token, r, &raw)
	if answer, ok := errors.AsType[*fleet.RemoteError](err); ok {
		return page, fmt.Errorf("agentaccount: the home answered %d %s", answer.Code, clipBody(answer.Body))
	}
	if errors.Is(err, fleet.ErrBadAnswer) {
		return page, fmt.Errorf("agentaccount: the page of the home: %w", err)
	}
	if err != nil {
		return page, err
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return page, fmt.Errorf("agentaccount: the page of the home: %w", err)
	}
	return page, nil
}

// clipBody gives the body of an answer that is not 2xx, for an error text.
func clipBody(body []byte) []byte { return bytes.TrimSpace(body[:min(len(body), 4096)]) }
