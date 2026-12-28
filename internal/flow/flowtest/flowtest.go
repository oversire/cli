// Package flowtest has the fakes that the tests of more than one package of flow use.
package flowtest

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

// Abs makes a Unix path of a test absolute on each system.
func Abs(path string) string {
	out, _ := filepath.Abs(path)
	return out
}

// NoAccounts is an agent account book with no account.
type NoAccounts struct{}

func (NoAccounts) Account(string) (agent.AgentAccountDef, bool, error) {
	return agent.AgentAccountDef{}, false, nil
}

// Vendors gives one fake adapter for each account.
type Vendors struct{ Adapter vendors.Adapter }

func (v Vendors) Provider(context.Context, vendors.AccountID) (vendors.Adapter, error) {
	return v.Adapter, nil
}
func (Vendors) Name(string) string          { return "Fake" }
func (Vendors) Emitted(string, string) bool { return false }

// Rows keeps the event rows. Its zero value is ready.
type Rows struct {
	mu     sync.Mutex
	drafts []event.Draft
}

func (r *Rows) Add(_ context.Context, d event.Draft) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drafts = append(r.drafts, d)
}

func (r *Rows) AddFor(ctx context.Context, _ session.DaemonSession, d event.Draft) { r.Add(ctx, d) }

func (r *Rows) Append(ctx context.Context, drafts []event.Draft) ([]event.Record, error) {
	for _, d := range drafts {
		r.Add(ctx, d)
	}
	return nil, nil
}

// Drafts gives a copy of the rows.
func (r *Rows) Drafts() []event.Draft {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.drafts)
}

// Summaries gives the summaries of the rows of the kinds.
func (r *Rows) Summaries(kinds ...string) []string {
	var out []string
	for _, d := range r.Drafts() {
		if slices.Contains(kinds, d.Kind) {
			out = append(out, d.Summary)
		}
	}
	return out
}

// Journal is the order journal in memory. Its zero value is ready.
type Journal struct {
	// Kept gets the id of each stored result for which it has room.
	Kept chan string
	m    sync.Map
}

func (j *Journal) Get(id string) (orders.Result, bool) {
	r, ok := j.m.Load(id)
	out, _ := r.(orders.Result)
	return out, ok
}

func (j *Journal) Put(r orders.Result, _ session.Op) {
	j.m.Store(r.Order, r)
	select {
	case j.Kept <- r.Order:
	default:
	}
}

func (*Journal) MarkSent(string) {}

// Executor is what the fake runtime oversire of a test machine does for each order. It adds no account env, and as the
// allow list it refuses each order.
type Executor struct{}

func (Executor) Has(id string) bool { return id == "oversire" }

func (Executor) Fill(_ context.Context, _ string, r session.LaunchRequest) (session.LaunchRequest, error) {
	return r, nil
}

func (Executor) Check(orders.WorkOrder) error { return errors.New("The allow list refuses the order.") }

// Started is the result of the start number n.
func (Executor) Started(n int) *session.WorkOrderResult {
	return &session.WorkOrderResult{PaneKey: "p1", Session: &session.SessionRef{ID: "s" + strconv.Itoa(n),
		Workspace: session.WorkspaceRef{Account: vendors.AccountID{Provider: "oversire", ID: "local"}, ID: "w1"}}}
}

// Runtimes is the answer of GET /v1/runtimes of the machine.
func (Executor) Runtimes() session.DaemonRuntimesPage {
	return session.DaemonRuntimesPage{Runtimes: []session.DaemonRuntime{
		{ID: "oversire", Reachable: true, Capabilities: []string{"workspaces", "agentKinds"}}}}
}
