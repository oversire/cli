package agentaccount

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

const (
	// MaxActorLen is the most characters of the agent and the via text of a caller.
	MaxActorLen   = 200
	maxReportBody = 1 << 20
	readLimit     = 20 * time.Second // a read on a member
	refreshLimit  = 25 * time.Second // the whole refresh
	readPath      = "/v1/agent-accounts/read"
)

// AccountIDRE matches an agent account id (agent-account.json AgentAccountID).
var AccountIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

var windowRefRE = regexp.MustCompile(`^[a-z_]+(/[^/:\s]{1,64})?$`)

// Group gives the roster of this machine (*fleet.Roster).
type Group interface {
	Snapshot() (fleet.Group, bool)
	Self() fleet.GroupMember
	MemberEndpoint(machine string) (base, token string, ok bool)
}

// secretReads reads the token secrets on home (*SecretReader).
type secretReads interface {
	ReadNow(ctx context.Context)
	Rows() []agent.AgentAccount
}

// Desk does the work of the accounts that needs more than the ledger: the reads of the machines of the group.
type Desk struct {
	Log *slog.Logger

	book    *Book
	ledger  *Ledger
	secrets secretReads
	group   Group
	remote  fleet.Remote
	human   func() string
}

// NewDesk takes a nil secrets until home reads the token secrets. The calls of remote need a time limit. human gives
// the user name of an ack or a levels change, with no email; nil or "" is the machine name of the caller.
func NewDesk(book *Book, ledger *Ledger, secrets secretReads, group Group, remote fleet.Remote, human func() string) *Desk {
	return &Desk{Log: slog.Default(), book: book, ledger: ledger, secrets: secrets, group: group, remote: remote, human: human}
}

// Named gives a person with no name the name of the user, else of the machine.
func (d *Desk) Named(a Actor) Actor {
	if a.Name == "" && d.human != nil {
		a.Name = d.human()
	}
	a.Name = cmp.Or(a.Name, a.Machine)
	return a
}

// ReadHere reads the accounts of this machine now.
func (d *Desk) ReadHere(ctx context.Context) agent.AgentAccountReport {
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	return d.book.ReadNow(ctx)
}

// ReadMachine reads the accounts of one machine now: this machine in process, another one through its read route.
func (d *Desk) ReadMachine(ctx context.Context, machine string) (agent.AgentAccountReport, error) {
	if machine == d.group.Self().Machine {
		return d.ReadHere(ctx), nil
	}
	base, token, ok := d.group.MemberEndpoint(machine)
	if !ok {
		return agent.AgentAccountReport{}, fmt.Errorf("agentaccount: no route to %s", machine)
	}
	return d.ask(ctx, machine, base, token)
}

// Refresh reads the accounts of home and of each other member now, and merges them. A member that does not
// answer keeps its last rows. Only a merge error is an error.
func (d *Desk) Refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, refreshLimit)
	defer cancel()
	var (
		mu   sync.Mutex
		errs []error
		wg   sync.WaitGroup
	)
	merge := func(rep agent.AgentAccountReport) {
		if _, err := d.ledger.Merge(ctx, rep); err != nil {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}
	}
	if g, ok := d.group.Snapshot(); ok && g.Cloud == nil {
		me := d.group.Self().Machine
		for _, m := range g.Members {
			if m.Machine == me {
				continue
			}
			base, token, ok := d.group.MemberEndpoint(m.Machine)
			if !ok {
				continue
			}
			wg.Go(func() {
				rep, err := d.ask(ctx, m.Machine, base, token)
				if err != nil {
					d.Log.DebugContext(ctx, "agentaccount: refresh of a member", "machine", m.Machine, "err", err)
					return
				}
				merge(rep)
			})
		}
	}
	merge(d.book.ReadNow(ctx))
	if d.secrets != nil {
		d.secrets.ReadNow(ctx)
		d.ledger.SetSecrets(ctx, d.secrets.Rows())
	}
	wg.Wait()
	return errors.Join(errs...)
}

// ask gets the read of one member. The report must be of that member.
func (d *Desk) ask(ctx context.Context, machine, base, token string) (agent.AgentAccountReport, error) {
	var rep agent.AgentAccountReport
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	// The raw answer: a 2xx answer with no body leaves it empty, and that is not a report.
	var raw json.RawMessage
	err := d.remote.Do(ctx, "POST", base+readPath, token, nil, &raw)
	if answer, ok := errors.AsType[*fleet.RemoteError](err); ok {
		return rep, fmt.Errorf("agentaccount: %s answered %d %s", machine, answer.Code, clipBody(answer.Body))
	}
	if errors.Is(err, fleet.ErrBadAnswer) {
		return rep, fmt.Errorf("agentaccount: the read of %s: %w", machine, err)
	}
	if err != nil {
		return rep, err
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		return rep, fmt.Errorf("agentaccount: the read of %s: %w", machine, err)
	}
	if rep.Machine != machine {
		return rep, fmt.Errorf("agentaccount: %s answered the accounts of %q", machine, rep.Machine)
	}
	return rep, CheckReport(rep)
}

// CheckReport checks the count of rows, each id and each origin list.
func CheckReport(rep agent.AgentAccountReport) error {
	if len(rep.Accounts) > maxReport {
		return fmt.Errorf("a report has at most %d accounts, not %d", maxReport, len(rep.Accounts))
	}
	for _, a := range rep.Accounts {
		if !AccountIDRE.MatchString(a.ID) {
			return fmt.Errorf("the account id %q is not valid", a.ID)
		}
		if len(a.Origins) == 0 {
			return fmt.Errorf("the account %s has no origin", a.ID)
		}
	}
	return nil
}

// CheckAck refuses an ack body that is not valid.
func CheckAck(in agent.AgentAccountAckRequest) error {
	var msg string
	switch {
	case in.Account != "" && !AccountIDRE.MatchString(in.Account):
		msg = "The account id " + in.Account + " is not valid."
	case in.Window != "" && !windowRefRE.MatchString(in.Window):
		msg = "The window " + in.Window + " is not valid. Use a key such as five_hour, or key/scope."
	case in.Level != "" && in.Level != agent.AgentLevelWarn && in.Level != agent.AgentLevelHigh && in.Level != agent.AgentLevelReached:
		msg = "The level must be warn, high or reached."
	case len(in.Agent) > MaxActorLen || len(in.Via) > MaxActorLen:
		msg = "The agent and the via text have at most 200 characters."
	default:
		return nil
	}
	return app.Refuse(app.Invalid, "%s", msg)
}

// Limits is the page of the plan limits with the counts of its accounts.
type Limits struct {
	agent.AgentAccountsPage
	WorstOpen agent.AgentLimitLevel `json:"worstOpen,omitempty"`
	Alerting  int                   `json:"-"` // accounts at Warn or higher
	Open      int                   `json:"-"` // accounts with a level that no acknowledge holds
}

// Limits gives the page and its counts. With refresh it reads each machine of the group first.
func (d *Desk) Limits(ctx context.Context, refresh bool) Limits {
	if refresh {
		if err := d.Refresh(ctx); err != nil {
			d.Log.WarnContext(ctx, "agentaccount: refresh", "err", err)
		}
	}
	data := Limits{AgentAccountsPage: d.ledger.Page()}
	for _, a := range data.Accounts {
		if a.Error != nil && a.Error.Code == agent.AccountErrUnsupported {
			continue
		}
		if atWarn(a.Level) {
			data.Alerting++
		}
		if level := OpenLevel(a, data.Acks); level != "" {
			data.Open++
			if level.Rank() > data.WorstOpen.Rank() {
				data.WorstOpen = level
			}
		}
	}
	return data
}
