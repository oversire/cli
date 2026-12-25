package agentaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/oversire/cli/wire"
)

const (
	outboxMin  = 2 * time.Second
	outboxMax  = 5 * time.Minute
	afterEdit  = 2 * time.Second // the wait after a change of the snapshot
	maxPage    = 4 << 20
	httpLimit  = 20 * time.Second
	reportPath = "/v1/agent-accounts/report"
)

// Home tells where the home daemon is (*group.Store). self is true on home, without a group and with a cloud home.
type Home interface {
	HomeEndpoint() (base, token string, self bool)
}

// Outbox sends the snapshot of the book to home and gives the page of home to the book. It has no queue:
// each send takes the newest snapshot.
type Outbox struct {
	book   *Book
	ledger *Ledger
	home   Home
	http   Doer
	log    *slog.Logger
	after  func(time.Duration) <-chan time.Time
}

func NewOutbox(book *Book, ledger *Ledger, home Home, client Doer, log *slog.Logger) *Outbox {
	if client == nil {
		client = &http.Client{Timeout: httpLimit}
	}
	if log == nil {
		log = slog.Default()
	}
	return &Outbox{book: book, ledger: ledger, home: home, http: client, log: log, after: time.After}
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
			o.log.Debug("agentaccount: outbox", "err", err, "retry", retry)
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

func (o *Outbox) post(ctx context.Context, base, token string, r wire.AgentAccountReport) (wire.AgentAccountsPage, error) {
	var page wire.AgentAccountsPage
	data, err := json.Marshal(r)
	if err != nil {
		return page, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+reportPath, bytes.NewReader(data))
	if err != nil {
		return page, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := o.http.Do(req)
	if err != nil {
		return page, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPage))
	if resp.StatusCode/100 != 2 {
		return page, fmt.Errorf("agentaccount: the home answered %d %s", resp.StatusCode, bytes.TrimSpace(body[:min(len(body), 4096)]))
	}
	if err != nil {
		return page, err
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return page, fmt.Errorf("agentaccount: the page of the home: %w", err)
	}
	return page, nil
}
