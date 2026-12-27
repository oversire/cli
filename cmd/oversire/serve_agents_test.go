package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/events/eventstest"
	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/agent/accountimport"
	"github.com/oversire/cli/internal/agent/agentaccount"
	"github.com/oversire/cli/internal/agent/agents"
	"github.com/oversire/cli/internal/core/event"
	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/prices"
)

// noRuntime is the runtime seam of the agent test: no session starts.
type noRuntime struct{}

func (noRuntime) Launch(context.Context, string, runtime.Order, session.LaunchRequest) (runtime.Started, error) {
	return runtime.Started{}, errors.New("no runtime")
}
func (noRuntime) Stop(context.Context, string, runtime.Order, session.SessionRef) error { return nil }
func (noRuntime) Get(string) (session.DaemonSession, bool)                              { return session.DaemonSession{}, false }
func (noRuntime) Watch() (<-chan string, func())                                        { return nil, func() {} }

type noKeys struct{}

func (noKeys) List() []agent.AgentSecretKey { return nil }

// goodProbe is the vendor seam of the account check.
type goodProbe struct{}

func (goodProbe) Probe(context.Context, agent.AgentAccountDef) (*agent.AgentAccount, *agent.AgentAccountError) {
	return &agent.AgentAccount{}, nil
}

// noImport is the loopback seam of the import.
type noImport struct{}

func (noImport) Do(context.Context, string, string, any, any) error { return nil }

// agentActions is the action table of the home "mbp" with real records and one session of agent time.
func agentActions(t *testing.T) *webserver.ActionBook {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	self := func() string { return "mbp" }
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	oplog, err := fleet.Open(filepath.Join(dir, "store.db"), webserver.RecordShapes(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { oplog.Close() })
	rows := eventstest.Open(t, nil)
	now := time.Now().UTC()
	if _, err := rows.Usage().AppendSpans(context.Background(), []usage.AgentSpan{{ID: "claude:a", Start: now.Add(-time.Minute), End: now,
		Machine: "mbp", Harness: "claude", Session: "sess-12345678", Kind: usage.SpanMachine, Sub: "test", Name: "go test", Source: usage.SpanTranscript}}); err != nil {
		t.Fatal(err)
	}
	db, err := corestore.Open(t.Context(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ledger, err := agentaccount.OpenLedger(t.Context(), agentaccount.LedgerOptions{DB: db, Machine: self, Events: noRows{}, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	defs := agentaccount.NewDefs(oplog, noKeys{}, ledger, noRows{}, self, nil).WithChecks(goodProbe{}, nil, self)
	ledger.SetDefined(defs)
	catalog := agents.NewCatalog(oplog, defs, noRows{}, self, nil).WithTests(agentStarter{noRuntime{}, noRuntime{}}, nil, nil, nil)
	book := webserver.NewActionBook(webserver.ActionOptions{Machine: "mbp", Log: log})
	imports := accountimport.NewImporter(noImport{}, os.UserHomeDir, exec.LookPath)
	addAgentActions(book, self, catalog, defs, agentaccount.NewDesk(nil, ledger, nil, nil, nil, nil), ledger, imports,
		prices.NewBook(oplog, defs, catalog, rows.Usage(), ledger, noRows{}, nil, nil, self), webserver.NewUsageRoutes(rows.Usage(), nil, nil, "mbp", "Sam"))
	return book
}

func TestServeAgentActions(t *testing.T) {
	book := agentActions(t)
	c, out, _ := testCLI(t, "")
	app := appDaemon(t, c, book.Routes()...)
	paired, _ := clientCLI(t, "")
	pairByCode(t, paired, newFakeTarget(t, book.Routes()...))
	const card = `{"card":{"name":"My Card","rows":[{"model":"m","validFrom":"2026-01-01","input":1,"output":2,"write5m":0,"write1h":0,"cacheRead":0}]}}`

	// In order: a later row reads what an earlier row saved.
	for _, tc := range []struct {
		id, args string
		want     string // the first line of the answer, or the error
		data     string // a part of the data
		person   bool   // an agent cannot run it
		host     bool   // a paired CLI cannot run it
	}{
		{id: "account.save", args: `{"id":"claude:btd","secretKey":"CLAUDE_CODE_OAUTH_TOKEN"}`, want: "Account claude:btd created.", data: `"login": "api_key"`},
		{id: "account.save", args: `{"id":"claude:btd","label":"Big","env":{"B":"2"}}`, want: "Account claude:btd saved.", data: `"secretKey": "CLAUDE_CODE_OAUTH_TOKEN"`},
		{id: "account.save", args: `{"id":"btd"}`, want: "The id is <harness>:<name>, for example claude:btd. The name has a–z, 0–9 and -."},
		{id: "account.list", args: `{}`, want: "1 account."},
		{id: "account.get", args: `{"id":"btd"}`, want: "Account claude:btd.", data: `"label": "Big"`},
		{id: "account.get", args: `{"id":"none"}`, want: "No account none."},
		{id: "account.check", args: `{"id":"claude:btd"}`, want: "claude:btd works on mbp."},
		{id: "agent.save", args: `{"name":"glm","cli":"claude","account":"claude:btd","mode":"plan","env":{"A":"1"}}`, want: "Agent glm created."},
		{id: "agent.save", args: `{"name":"glm","mode":""}`, want: "Agent glm saved.", data: `"account": "claude:btd"`},
		{id: "agent.save", args: `{"name":"*"}`, want: "Give the name of the agent."},
		{id: "agent.list", args: `{}`, want: "1 agent."},
		{id: "agent.get", args: `{"name":"glm"}`, want: "Agent glm.", data: `"key": "A"`},
		{id: "agent.get", args: `{"name":"glm","scope":"local"}`, want: "Each agent is on the home machine now."},
		{id: "agent.list", args: `{"scope":"local"}`, want: "Each agent is on the home machine now."},
		{id: "agent.save", args: `{"name":"glm","scope":"local"}`, want: "Each agent is on the home machine now."},
		{id: "agent.remove", args: `{"name":"glm","scope":"local"}`, want: "Each agent is on the home machine now."},
		{id: "agent.test", args: `{"name":"glm","scope":"local"}`, want: "Each agent is on the home machine now."},
		{id: "agent.test", args: `{"name":"glm"}`, want: "Agent glm failed on mbp: no runtime."},
		{id: "agent.test", args: `{"name":"glm","machine":"mini"}`, want: "This daemon is on mbp, not on mini. Run the test on that machine."},
		{id: "prices.setAccount", args: `{"account":"claude:btd","kind":"subscription","fee":20}`, want: "claude:btd is priced as Subscription · $20 a month."},
		{id: "prices.saveCard", args: card, want: "Saved My Card with 1 rows."},
		{id: "prices.card", args: `{"card":"my-card"}`, want: "My Card: 1 rows."},
		{id: "prices.list", args: `{}`, want: "", data: `"my-card"`},
		{id: "prices.removeCard", args: `{"card":"my-card"}`, want: "Removed the rate card my-card.", person: true},
		{id: "limits.show", args: `{}`, want: "0 accounts. 0 are at Warn or higher, 0 are not acknowledged."},
		{id: "limits.ack", args: `{}`, want: "All accounts acknowledged."},
		{id: "limits.ack", args: `{"account":"none"}`, want: "No agent account none."},
		{id: "limits.setLevels", args: `{"warnAt":60,"highAt":85}`, want: "Warn at 60%, High at 85%."},
		{id: "limits.setLevels", args: `{"warnAt":90,"highAt":85}`, want: "Warn must be below High."},
		{id: "time.tie", args: `{"item":"oversire-1","session":"sess-12345678"}`, want: "Tied 1 span and 0 usage rows of session sess-123 to OVERSIRE-1."},
		{id: "account.importScan", args: `{}`, want: "0 scripts found.", host: true},
		{id: "account.import", args: `{}`, want: "Imported 0 accounts, 0 agents and 0 secrets.", person: true, host: true},
		{id: "account.remove", args: `{"id":"btd"}`, want: "The account claude:btd is used by the agents glm. Change or remove them first.", person: true},
		{id: "agent.remove", args: `{"name":"glm"}`, want: "Agent glm removed.", person: true},
		{id: "account.remove", args: `{"id":"btd"}`, want: "Account claude:btd removed.", person: true},
	} {
		if tc.person {
			agentEnv(c, map[string]string{"CLAUDE_CODE_SESSION_ID": "5b6e"})
			if err := runArgs(c, "app", "run", tc.id, tc.args); err == nil || err.Error() != "An agent cannot run "+tc.id+". Ask the user to run it." {
				t.Errorf("%s by an agent: %v", tc.id, err)
			}
		}
		if tc.host {
			if err := runArgs(paired, "app", "run", tc.id, tc.args); err == nil || err.Error() != tc.id+" runs only from a CLI on mbp." {
				t.Errorf("%s by a paired CLI: %v", tc.id, err)
			}
		}
		agentEnv(c, nil)
		out.Reset()
		got, data := "", ""
		if err := runArgs(c, "app", "run", tc.id, tc.args); err != nil {
			got = err.Error()
		} else {
			got, data, _ = strings.Cut(out.String(), "\n")
		}
		if tc.want != "" && got != tc.want || !strings.Contains(data, tc.data) {
			t.Errorf("%s %s: %q, data %s", tc.id, tc.args, got, data)
		}
	}
	if app.count() != 0 {
		t.Fatal("an action went to the app")
	}
}

type noRows struct{}

func (noRows) Add(context.Context, event.Draft) {}

func (noRows) AddFor(context.Context, session.DaemonSession, event.Draft) {}
