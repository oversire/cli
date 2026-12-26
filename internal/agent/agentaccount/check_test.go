package agentaccount

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/app"

	"github.com/oversire/cli/internal/agent"

	agentwire "github.com/trebi-ai/agent-wire"
)

const checkToken = "sk-ant-oat01-CHECK-SECRET-TOKEN-VALUE"

func zaiDef() agent.AgentAccountDef {
	return agent.AgentAccountDef{ID: "claude:btd", Harness: "claude", Provider: agent.ProviderCustom, Login: agent.AccountLoginOAuth, SecretKey: "CLAUDE_CODE_OAUTH_TOKEN",
		BaseURL: "https://proxy.example.com/api", Models: map[string]string{"opus": "m-1"}}
}

func checkFixture(t *testing.T, def agent.AgentAccountDef) (*defsFixture, *srFixture) {
	t.Helper()
	f := newDefs(t)
	if _, err := f.defs.Put(context.Background(), def, person); err != nil {
		t.Fatal(err)
	}
	sr := newSecretReader(t, visorClaude())
	sr.secrets.values = map[string]string{"account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN": checkToken}
	f.defs.WithChecks(sr.SecretReader, nil, func() string { return self })
	return f, sr
}

func TestCheckSecretEnvNotArgv(t *testing.T) {
	f, sr := checkFixture(t, zaiDef())
	res, err := f.defs.Check(context.Background(), "claude:btd", "")
	if err != nil {
		t.Fatal(err)
	}
	if sr.prober.count() != 1 {
		t.Fatalf("probes = %d", sr.prober.count())
	}
	q := sr.prober.calls[0].query
	if q.Env["CLAUDE_CODE_OAUTH_TOKEN"] != checkToken || q.Env["ANTHROPIC_BASE_URL"] != "https://proxy.example.com/api" ||
		q.Env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "m-1" || q.Home != sr.probe || q.Binary != "/data/visor/bin/claude" {
		t.Fatalf("query = %+v", q)
	}
	if strings.Contains(q.Binary+q.Home, checkToken) {
		t.Fatal("the value is in the argv inputs")
	}
	if !res.OK || res.Account != "claude:btd" || res.Machine != self || res.Observed == nil || res.Error != nil || res.Observed.Plan != "max" {
		t.Fatalf("res = %+v", res)
	}
	o := res.Observed.Origins
	if len(o) != 1 || o[0].Scope != "account" || o[0].Agent != "claude:btd" || res.Observed.ID == "" || strings.Contains(res.Observed.ID, ":") {
		t.Fatalf("observed = %+v", res.Observed)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), checkToken) || strings.Contains(sr.log.String(), checkToken) {
		t.Fatalf("the value leaked: %s", b)
	}
}

func TestCheckErrorHoldsNoValue(t *testing.T) {
	f, sr := checkFixture(t, zaiDef())
	sr.prober.err = errors.New("401 for " + checkToken + " at the proxy\nsecond line")
	res, err := f.defs.Check(context.Background(), "claude:btd", "")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	if res.OK || res.Error == nil || res.Error.Code != agent.AccountErrFailed || res.Observed != nil || strings.Contains(string(b), checkToken) ||
		strings.Contains(string(b), "second line") {
		t.Fatalf("res = %s", b)
	}

	// An answer with no limit numbers still tells that the login works.
	sr.prober.err = agentwire.ErrLimitsUnavailable
	res, _ = f.defs.Check(context.Background(), "claude:btd", "")
	if !res.OK || res.Observed == nil || res.Observed.Error == nil || res.Observed.Error.Code != agent.AccountErrUnavailable {
		t.Fatalf("res = %+v", res)
	}
}

func TestCheckNeedsTheValueAndTheHarness(t *testing.T) {
	f, sr := checkFixture(t, zaiDef())
	sr.secrets.values = nil
	res, _ := f.defs.Check(context.Background(), "claude:btd", "")
	if res.OK || res.Error == nil || !strings.Contains(res.Error.Message, "no value for CLAUDE_CODE_OAUTH_TOKEN") || sr.prober.count() != 0 {
		t.Fatalf("res = %+v", res)
	}
	sr.secrets.values = map[string]string{"account/claude:btd/CLAUDE_CODE_OAUTH_TOKEN": checkToken}
	f.defs.WithChecks(NewSecretReader(sr.secrets, sr.prober, srBins{}, func() string { return self }, "", nil), nil, func() string { return self })
	res, _ = f.defs.Check(context.Background(), "claude:btd", "")
	if res.OK || res.Error == nil || !strings.Contains(res.Error.Message, "Install claude") {
		t.Fatalf("res = %+v", res)
	}
	if _, err := f.defs.Check(context.Background(), "claude:none", ""); !app.NotFound.Of(err) {
		t.Fatalf("missing: %v", err)
	}
}

func TestCheckAPIKeyStartsNoChild(t *testing.T) {
	def := agent.AgentAccountDef{ID: "claude:btd", Harness: "claude", Provider: agent.ProviderZAI, Login: agent.AccountLoginAPIKey, SecretKey: "ANTHROPIC_AUTH_TOKEN"}
	f, sr := checkFixture(t, def)
	sr.secrets.values = map[string]string{"account/claude:btd/ANTHROPIC_AUTH_TOKEN": checkToken}
	res, _ := f.defs.Check(context.Background(), "claude:btd", "")
	if !res.OK || sr.prober.count() != 0 || res.Observed == nil || res.Observed.Login != agent.AgentLoginAPIKey ||
		res.Observed.Error == nil || res.Observed.Error.Message != "An API key login gets no limit numbers." {
		t.Fatalf("res = %+v", res)
	}
}

type fakeMachines struct {
	reps  map[string]agent.AgentAccountReport
	asked []string
}

func (f *fakeMachines) ReadMachine(_ context.Context, machine string) (agent.AgentAccountReport, error) {
	f.asked = append(f.asked, machine)
	r, ok := f.reps[machine]
	if !ok {
		return r, errors.New("no route")
	}
	return r, nil
}

func TestCheckSubscriptionAsksMachine(t *testing.T) {
	f := newDefs(t)
	_, _ = f.defs.Put(context.Background(), agent.AgentAccountDef{ID: "claude:personal", Harness: "claude", Provider: agent.ProviderAnthropic, Login: agent.AccountLoginSubscription,
		Machines: []string{"mini", "mbp"}}, person)
	fm := &fakeMachines{reps: map[string]agent.AgentAccountReport{
		"mbp":  {Machine: "mbp", Accounts: []agent.AgentAccount{loginRow("mbp", t0, fiveHour(20, nil))}},
		"mini": {Machine: "mini"},
	}}
	f.defs.WithChecks(nil, fm, func() string { return self })
	res, err := f.defs.Check(context.Background(), "claude:personal", "mbp")
	if err != nil || !res.OK || res.Machine != "mbp" || res.Observed == nil || res.Observed.ID != acctID || len(fm.asked) != 1 || fm.asked[0] != "mbp" {
		t.Fatalf("res = %+v %v asked %v", res, err, fm.asked)
	}
	// The default machine is home. It has no login here.
	res, _ = f.defs.Check(context.Background(), "claude:personal", "")
	if res.OK || res.Machine != self || res.Error == nil || !strings.Contains(res.Error.Message, "No claude login on mini") {
		t.Fatalf("res = %+v", res)
	}
	// A machine that does not answer.
	_, _ = f.defs.Put(context.Background(), agent.AgentAccountDef{ID: "claude:any", Harness: "claude", Provider: agent.ProviderAnthropic, Login: agent.AccountLoginSubscription}, person)
	res, _ = f.defs.Check(context.Background(), "claude:any", "mba")
	if res.OK || res.Error == nil || res.Error.Message != "mba did not answer." {
		t.Fatalf("res = %+v", res)
	}
	// An account that does not run on the machine.
	if _, err := f.defs.Check(context.Background(), "claude:personal", "mba"); !app.Invalid.Of(err) {
		t.Fatalf("unusable machine: %v", err)
	}
	// The read of the machine failed.
	fm.reps["mbp"] = agent.AgentAccountReport{Machine: "mbp", Accounts: []agent.AgentAccount{{ID: acctID, Harness: "claude",
		Origins: []agent.AgentAccountOrigin{{Kind: agent.OriginLogin, Machine: "mbp"}}, Error: &agent.AgentAccountError{Code: agent.AccountErrFailed, Message: "not logged in"}}}}
	res, _ = f.defs.Check(context.Background(), "claude:personal", "mbp")
	if res.OK || res.Error == nil || res.Error.Message != "not logged in" {
		t.Fatalf("res = %+v", res)
	}
}
