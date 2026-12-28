package pace

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
)

// StartAccounts gives the account that a new start uses (*agentaccount.Book).
type StartAccounts interface {
	StartAccount(runtime, harness, defined string) (string, bool)
}

// HomeFinder gives the home of the group (fleet.Roster): the base URL and the token to call it, or self when this
// machine is home, and the name of the home machine.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
	Info() (id, home string)
}

// ReadHome asks home for the pace page of one account (GET /v1/pace).
type ReadHome func(ctx context.Context, base, token, account string) (PacePage, error)

// Starts asks the pace of the account of a new start before it goes (OVERSIRE-1145). On home it reads the book. On a
// member it asks home. A hold writes one pace.held row.
type Starts struct {
	accounts StartAccounts
	book     *Book
	home     HomeFinder
	read     ReadHome
	events   Events
	clock    func() time.Time
}

// NewStarts makes the starts. read asks home from a member.
func NewStarts(accounts StartAccounts, book *Book, home HomeFinder, read ReadHome, events Events) *Starts {
	return &Starts{accounts: accounts, book: book, home: home, read: read, events: events, clock: book.clock}
}

// Hold gives why the pace holds a new start of the item on the harness, and true. False: the start can go.
// work is the kind of automatic work. A start names a harness: the account comes from the rules of the linker.
func (s *Starts) Hold(ctx context.Context, item, harness, defined string, work PaceWork) (PaceHold, bool) {
	item = strings.ToUpper(strings.TrimSpace(item))
	account, ok := s.accounts.StartAccount(agent.RuntimeOversire, harness, defined)
	if !ok {
		return PaceHold{}, false
	}
	h, ok := s.ask(ctx, account, work)
	if ok {
		s.held(ctx, item, h, work)
	}
	return h, ok
}

// ask gives the hold of the account now: from the book on home, from home on a member. A member that cannot reach
// home holds the start as failed, with a text that names the fix.
func (s *Starts) ask(ctx context.Context, account string, work PaceWork) (PaceHold, bool) {
	base, token, self := s.home.MirrorHome()
	if self {
		return s.book.Hold(account, work)
	}
	page, err := s.read(ctx, base, token, account)
	if err != nil {
		_, home := s.home.Info()
		return PaceHold{Account: account, State: PaceFailed,
			Text: fmt.Sprintf("OverSire cannot read the pace from home %s. New automatic starts on this account wait.", home)}, true
	}
	if len(page.Accounts) == 0 {
		return PaceHold{}, false
	}
	return HoldOf(page.Accounts[0], page.Settings, work)
}

// heldPayload is the pace.held payload of a start.
type heldPayload struct {
	Account string     `json:"account"`
	Harness string     `json:"harness,omitempty"`
	Work    PaceWork   `json:"work"`
	State   PaceLevel  `json:"state"`
	Window  string     `json:"window,omitempty"`
	Until   *time.Time `json:"until,omitempty"`
}

// held writes the pace.held row of a hold. The id has the item, the account and the end time: the events table keeps
// one row for an id, so a start that the same hold stops again writes no second row.
func (s *Starts) held(ctx context.Context, item string, h PaceHold, work PaceWork) {
	if s.events == nil {
		return
	}
	until := "-"
	if h.Until != nil {
		until = strconv.FormatInt(h.Until.Unix(), 10)
	}
	s.events.AddFor(ctx, session.DaemonSession{}, event.Draft{
		ID: "pace:held:" + item + ":" + h.Account + ":" + until, At: s.clock().UTC(), Kind: KindPaceHeld, Item: item,
		ActorType: event.ActorSystem, Actor: rowActor, Via: rowVia, Summary: "Start of " + item + " held: " + h.Text,
		Payload: payload(heldPayload{Account: h.Account, Harness: h.Harness, Work: work, State: h.State, Window: h.Window, Until: h.Until}),
	})
}
