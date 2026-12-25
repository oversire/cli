package agentaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	maxReportBody = 1 << 20
	readLimit     = 20 * time.Second // a read on a member
	refreshLimit  = 25 * time.Second // the whole refresh
	readPath      = "/v1/agent-accounts/read"
)

// AccountIDRE matches an agent account id (agent-account.json AgentAccountID).
var AccountIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// Group gives the roster of this machine (*group.Store).
type Group interface {
	Snapshot() (wire.Group, bool)
	Self() wire.GroupMember
	MemberEndpoint(machine string) (base, token string, ok bool)
}

// secretReads reads the token secrets on home (*SecretReader).
type secretReads interface {
	ReadNow(ctx context.Context)
	Rows() []wire.AgentAccount
}

// Routes serves the agent account routes. Each daemon keeps a ledger: home merges the group, and without a group
// or with a cloud home each daemon merges only its own rows.
type Routes struct {
	Log *slog.Logger

	book    *Book
	ledger  *Ledger
	secrets secretReads
	group   Group
	events  Events
	http    Doer
	clock   func() time.Time
	human   func() string
	fwd     Wrapper
}

// NewRoutes takes a nil secrets until home reads the token secrets. human gives the user name of an ack or a
// levels change, with no email (capture.Writer.Human); nil or "" is the machine name of the caller.
func NewRoutes(book *Book, ledger *Ledger, secrets secretReads, group Group, events Events, client Doer, clock func() time.Time, human func() string) *Routes {
	if client == nil {
		client = &http.Client{Timeout: httpLimit}
	}
	if clock == nil {
		clock = time.Now
	}
	return &Routes{Log: slog.Default(), book: book, ledger: ledger, secrets: secrets, group: group, events: events, http: client, clock: clock, human: human}
}

func (r *Routes) Routes() []server.Route {
	return append(r.userRoutes(),
		server.Route{Pattern: "POST /v1/agent-accounts/report", Access: server.Member, Handle: r.home(r.report)},
		server.Route{Pattern: "POST /v1/agent-accounts/read", Access: server.Member, Handle: r.read},
	)
}

// notHome is the 409 body, as in the other home routes.
type notHome struct {
	Error string `json:"error"`
	Home  string `json:"home"`
}

// home answers 409 on a member of a group with a daemon home. Without a group or with a cloud home, each daemon
// answers from its own ledger.
func (r *Routes) home(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if g, ok := r.group.Snapshot(); ok && g.Cloud == nil && g.Home != "" && g.Home != r.group.Self().Machine {
			server.WriteJSON(w, http.StatusConflict, notHome{Error: g.Home + " is home", Home: g.Home})
			return
		}
		next(w, req)
	}
}

func (r *Routes) report(w http.ResponseWriter, req *http.Request) {
	c, ok := server.CallerFrom(req.Context())
	if !ok || c.Loopback || !c.IsDaemon() {
		server.WriteError(w, http.StatusForbidden, "only a daemon of the group reports agent accounts")
		return
	}
	var rep wire.AgentAccountReport
	if err := server.ReadJSON(req, maxReportBody, &rep); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, server.ErrTooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		server.WriteError(w, code, "bad json: "+err.Error())
		return
	}
	if rep.Machine != c.Machine {
		server.WriteError(w, http.StatusForbidden, "a daemon reports only the agent accounts of its own machine")
		return
	}
	if err := checkReport(rep); err != nil {
		server.WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := r.ledger.Merge(req.Context(), rep)
	if err != nil {
		server.WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	server.WriteJSON(w, http.StatusOK, page)
}

// checkReport checks the count of rows, each id and each origin list.
func checkReport(rep wire.AgentAccountReport) error {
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

// read reads the accounts of this machine now, for a refresh of home.
func (r *Routes) read(w http.ResponseWriter, req *http.Request) {
	c, _ := server.CallerFrom(req.Context())
	g, ok := r.group.Snapshot()
	if !ok || c.Loopback || !c.IsDaemon() || c.Machine != g.Home {
		server.WriteError(w, http.StatusForbidden, "only the home daemon asks for a read of the agent accounts")
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), readLimit)
	defer cancel()
	server.WriteJSON(w, http.StatusOK, r.book.ReadNow(ctx))
}

// ReadMachine reads the accounts of one machine now: this machine in process, another one through its read route.
func (r *Routes) ReadMachine(ctx context.Context, machine string) (wire.AgentAccountReport, error) {
	if machine == r.group.Self().Machine {
		ctx, cancel := context.WithTimeout(ctx, readLimit)
		defer cancel()
		return r.book.ReadNow(ctx), nil
	}
	base, token, ok := r.group.MemberEndpoint(machine)
	if !ok {
		return wire.AgentAccountReport{}, fmt.Errorf("agentaccount: no route to %s", machine)
	}
	return r.ask(ctx, machine, base, token)
}

// Refresh reads the accounts of home and of each other member now, and merges them. A member that does not
// answer keeps its last rows. Only a merge error is an error.
func (r *Routes) Refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, refreshLimit)
	defer cancel()
	var (
		mu   sync.Mutex
		errs []error
		wg   sync.WaitGroup
	)
	merge := func(rep wire.AgentAccountReport) {
		if _, err := r.ledger.Merge(ctx, rep); err != nil {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}
	}
	if g, ok := r.group.Snapshot(); ok && g.Cloud == nil {
		me := r.group.Self().Machine
		for _, m := range g.Members {
			if m.Machine == me {
				continue
			}
			base, token, ok := r.group.MemberEndpoint(m.Machine)
			if !ok {
				continue
			}
			wg.Go(func() {
				rep, err := r.ask(ctx, m.Machine, base, token)
				if err != nil {
					r.Log.Debug("agentaccount: refresh of a member", "machine", m.Machine, "err", err)
					return
				}
				merge(rep)
			})
		}
	}
	merge(r.book.ReadNow(ctx))
	if r.secrets != nil {
		r.secrets.ReadNow(ctx)
		r.ledger.SetSecrets(ctx, r.secrets.Rows())
	}
	wg.Wait()
	return errors.Join(errs...)
}

// ask gets the read of one member. The report must be of that member.
func (r *Routes) ask(ctx context.Context, machine, base, token string) (wire.AgentAccountReport, error) {
	var rep wire.AgentAccountReport
	ctx, cancel := context.WithTimeout(ctx, readLimit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+readPath, http.NoBody)
	if err != nil {
		return rep, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return rep, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReportBody))
	if resp.StatusCode/100 != 2 {
		return rep, fmt.Errorf("agentaccount: %s answered %d %s", machine, resp.StatusCode, bytes.TrimSpace(body[:min(len(body), 4096)]))
	}
	if err != nil {
		return rep, err
	}
	if err := json.Unmarshal(body, &rep); err != nil {
		return rep, fmt.Errorf("agentaccount: the read of %s: %w", machine, err)
	}
	if rep.Machine != machine {
		return rep, fmt.Errorf("agentaccount: %s answered the accounts of %q", machine, rep.Machine)
	}
	return rep, checkReport(rep)
}
