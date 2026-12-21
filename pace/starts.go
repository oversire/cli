package pace

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// StartAccounts gives the account that a new start uses (*agentaccount.Book).
type StartAccounts interface {
	StartAccount(runtime, harness, defined string) (string, bool)
}

// HomeFinder gives the home of the group (group.Store): the base URL and the token to call it, or self when this
// machine is home, and the name of the home machine.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
}

// Starts asks the pace of the account of a new start before it goes (OVERSIRE-1145). On home it reads the book. On a
// member it asks home. A hold writes one pace.held row.
type Starts struct {
	accounts StartAccounts
	book     *Book
	home     HomeFinder
	client   *http.Client
	events   Events
	machine  func() string
	clock    func() time.Time
}

// NewStarts makes the starts. A nil client gets a client with a 10 s limit.
func NewStarts(accounts StartAccounts, book *Book, home HomeFinder, client *http.Client, events Events) *Starts {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &Starts{accounts: accounts, book: book, home: home, client: client, events: events, machine: book.machine, clock: book.clock}
}

// Hold gives why the pace holds a new start of the item on the harness, and true. False: the start can go.
// work is the kind of automatic work. A start names a harness: the account comes from the rules of the linker.
func (s *Starts) Hold(ctx context.Context, item, harness, defined string, work wire.PaceWork) (wire.PaceHold, bool) {
	item = strings.ToUpper(strings.TrimSpace(item))
	account, ok := s.accounts.StartAccount(wire.RuntimeOversire, harness, defined)
	if !ok {
		return wire.PaceHold{}, false
	}
	h, ok := s.ask(ctx, account, work)
	if ok {
		s.held(item, h, work)
	}
	return h, ok
}

// ask gives the hold of the account now: from the book on home, from home on a member. A member that cannot reach
// home holds the start as failed, with a text that names the fix.
func (s *Starts) ask(ctx context.Context, account string, work wire.PaceWork) (wire.PaceHold, bool) {
	base, token, self := s.home.MirrorHome()
	if self {
		return s.book.Hold(account, work)
	}
	page, err := s.readHome(ctx, base, token, account)
	if err != nil {
		_, home := s.home.Info()
		return wire.PaceHold{Account: account, State: wire.PaceFailed,
			Text: fmt.Sprintf("OverSire cannot read the pace from home %s. New automatic starts on this account wait.", home)}, true
	}
	if len(page.Accounts) == 0 {
		return wire.PaceHold{}, false
	}
	return HoldOf(page.Accounts[0], page.Settings, work)
}

// readHome sends GET /v1/pace?account=ID to home with the token of the group.
func (s *Starts) readHome(ctx context.Context, base, token, account string) (wire.PacePage, error) {
	var page wire.PacePage
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/pace?account="+url.QueryEscape(account), nil)
	if err != nil {
		return page, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(server.ForwardedHeader, "1")
	resp, err := s.client.Do(req)
	if err != nil {
		return page, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusOK {
		return page, fmt.Errorf("home answered %s to GET /v1/pace", resp.Status)
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return page, fmt.Errorf("the pace of home is not valid: %w", err)
	}
	return page, nil
}

// heldPayload is the pace.held payload of a start.
type heldPayload struct {
	Account string         `json:"account"`
	Harness string         `json:"harness,omitempty"`
	Work    wire.PaceWork  `json:"work"`
	State   wire.PaceLevel `json:"state"`
	Window  string         `json:"window,omitempty"`
	Until   *time.Time     `json:"until,omitempty"`
}

// held writes the pace.held row of a hold. The id has the item, the account and the end time: the events table keeps
// one row for an id, so a start that the same hold stops again writes no second row.
func (s *Starts) held(item string, h wire.PaceHold, work wire.PaceWork) {
	if s.events == nil {
		return
	}
	until := "-"
	if h.Until != nil {
		until = strconv.FormatInt(h.Until.Unix(), 10)
	}
	s.events.AddFor(wire.DaemonSession{}, wire.EventDraft{
		ID: "pace:held:" + item + ":" + h.Account + ":" + until, At: s.clock().UTC(), Kind: wire.KindPaceHeld, Item: item,
		ActorType: wire.ActorSystem, Actor: rowActor, Via: rowVia, Summary: "Start of " + item + " held: " + h.Text,
		Payload: payload(heldPayload{Account: h.Account, Harness: h.Harness, Work: work, State: h.State, Window: h.Window, Until: h.Until}),
	})
}
