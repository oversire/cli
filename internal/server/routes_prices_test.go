package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentdef "github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
	"github.com/oversire/cli/internal/usage/prices"
)

// priceAccounts are the ids of the defined accounts of the price routes. No agent is defined.
type priceAccounts []string

func (f priceAccounts) List() ([]agentdef.AgentAccountView, error) {
	out := []agentdef.AgentAccountView{}
	for _, id := range f {
		harness, _, _ := strings.Cut(id, ":")
		out = append(out, agentdef.AgentAccountView{Def: agentdef.AgentAccountDef{ID: id, Harness: harness, Env: []agentdef.AgentEnvVar{}}})
	}
	return out, nil
}

type noAgents struct{}

func (noAgents) List() ([]agentdef.AgentView, error) { return nil, nil }

// noPriceUsage has no usage.
type noPriceUsage struct{}

func (noPriceUsage) AccountHours(context.Context, string, usage.AccountLinks, time.Time, time.Time) ([]usage.UsageCell, error) {
	return nil, nil
}

func (noPriceUsage) AccountItemHours(context.Context, string, usage.AccountLinks, time.Time, time.Time) ([]usage.UsageCell, error) {
	return nil, nil
}

func (noPriceUsage) LoginHarnesses(context.Context, usage.AccountLinks, time.Time, time.Time) ([]string, error) {
	return nil, nil
}

type priceRows struct {
	mu   sync.Mutex
	rows []event.Draft
}

func (f *priceRows) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, d)
}

// take gives the rows since the last call.
func (f *priceRows) take() []event.Draft {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.rows
	f.rows = nil
	return out
}

func newPriceBook(t *testing.T, accounts ...string) (*prices.Book, *priceRows) {
	t.Helper()
	records, err := fleet.Open(filepath.Join(t.TempDir(), "store.db"), fleet.Shapes{}, func() time.Time { return t0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = records.Close() })
	rows := &priceRows{}
	return prices.NewBook(records, priceAccounts(accounts), noAgents{}, noPriceUsage{}, nil, rows,
		func() *time.Location { return time.UTC }, func() time.Time { return t0 }, func() string { return "dev-home" }), rows
}

// priceServer runs the price routes of book on the machine self.
func priceServer(t *testing.T, book *prices.Book, fwd *server.Forward, self string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range server.PriceRoutes(book, fwd, func() string { return self }) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

const zaiBody = `{"id":"zai","name":"Z.ai","rows":[{"model":"glm-5.3","validFrom":"2026-11-01","input":1,"output":3,"write5m":1,"write1h":1,"cacheRead":0.1}]}`

func TestCardRouteIDMismatch(t *testing.T) {
	book, _ := newPriceBook(t)
	srv := priceServer(t, book, nil, "mbp")
	if code, body := doReq(t, "PUT", srv.URL+"/v1/prices/cards/zai", strings.Replace(zaiBody, `"id":"zai"`, `"id":"other"`, 1)); code != 400 {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := doReq(t, "PUT", srv.URL+"/v1/prices/cards/zai", zaiBody); code != 200 {
		t.Fatalf("put %d", code)
	}
	if code, _ := doReq(t, "PUT", srv.URL+"/v1/prices/cards/Bad_Id", zaiBody); code != 400 {
		t.Fatalf("bad id %d", code)
	}
}

func TestDeleteCardHumanOnly(t *testing.T) {
	book, _ := newPriceBook(t)
	srv := priceServer(t, book, nil, "mbp")
	doReq(t, "PUT", srv.URL+"/v1/prices/cards/zai", zaiBody)
	if code, _ := doReq(t, "DELETE", srv.URL+"/v1/prices/cards/zai", "", server.AgentHeader, "claude/s1"); code != 403 {
		t.Fatalf("agent %d", code)
	}
	if code, _ := doReq(t, "DELETE", srv.URL+"/v1/prices/cards/zai", ""); code != 204 {
		t.Fatalf("person %d", code)
	}
}

func TestPutCardAgentAllowed(t *testing.T) {
	book, rows := newPriceBook(t)
	srv := priceServer(t, book, nil, "mbp")
	if code, body := doReq(t, "PUT", srv.URL+"/v1/prices/cards/zai", zaiBody, server.AgentHeader, "claude/s1"); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	got := rows.take()
	if len(got) != 1 || got[0].ActorType != event.ActorAgent || got[0].Kind != prices.KindPriceChanged {
		t.Fatalf("%+v", got)
	}
}

func TestPutCardImportAction(t *testing.T) {
	book, rows := newPriceBook(t)
	srv := priceServer(t, book, nil, "mbp")
	if code, body := doReq(t, "PUT", srv.URL+"/v1/prices/cards/zai?via=import", zaiBody); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got := rows.take(); len(got) != 1 || !strings.Contains(string(got[0].Payload), `"imported"`) {
		t.Fatalf("%+v", got)
	}
	if code, _ := doReq(t, "PUT", srv.URL+"/v1/prices/cards/zai?via=x", zaiBody); code != 400 {
		t.Fatalf("via %d", code)
	}
}

func TestCardAtDate(t *testing.T) {
	book, _ := newPriceBook(t)
	srv := priceServer(t, book, nil, "mbp")
	body := `{"id":"zai","name":"Z.ai","rows":[
		{"model":"glm-5.3","validFrom":"2026-11-01","input":1,"output":1,"write5m":1,"write1h":1,"cacheRead":1},
		{"model":"glm-5.3","validFrom":"2026-12-10","input":2,"output":2,"write5m":2,"write1h":2,"cacheRead":2}]}`
	doReq(t, "PUT", srv.URL+"/v1/prices/cards/zai", body)
	code, out := doReq(t, "GET", srv.URL+"/v1/prices/cards/zai?at=2026-12-09", "")
	var v usage.RateCardView
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 200 || len(v.InForce) != 1 || v.InForce[0].Input != 1 {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := doReq(t, "GET", srv.URL+"/v1/prices/cards/zai?at=yesterday", ""); code != 400 {
		t.Fatalf("bad at %d", code)
	}
	if code, _ := doReq(t, "GET", srv.URL+"/v1/prices/cards/nope", ""); code != 404 {
		t.Fatalf("missing %d", code)
	}
}

func TestAccountPriceRoute(t *testing.T) {
	book, _ := newPriceBook(t, "claude:personal")
	srv := priceServer(t, book, nil, "mbp")
	put := `{"account":"claude:personal","kind":"subscription","fee":200,"renewDay":3}`
	if code, body := doReq(t, "PUT", srv.URL+"/v1/agent-accounts/claude:personal/price", put); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	code, out := doReq(t, "GET", srv.URL+"/v1/agent-accounts/claude:personal/price", "")
	var v usage.AccountPriceView
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 200 || v.Pricing.Kind != usage.PricingSubscription || v.Factor == nil {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := doReq(t, "PUT", srv.URL+"/v1/agent-accounts/claude:personal/price", strings.Replace(put, "claude:personal", "claude:other", 1)); code != 400 {
		t.Fatalf("mismatch %d", code)
	}
	if code, _ := doReq(t, "GET", srv.URL+"/v1/agent-accounts/claude:nobody/price", ""); code != 404 {
		t.Fatalf("missing %d", code)
	}
}

func TestPricesRouteForwardsOnMember(t *testing.T) {
	book, _ := newPriceBook(t)
	var seen []string
	home := priceServer(t, book, nil, "mbp")
	spy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+r.Header.Get(server.ForwardedHeader))
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, home.URL+r.URL.RequestURI(), r.Body)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(spy.Close)
	fwd := server.NewForward(homeIs{machine: "mba", home: "mbp", base: spy.URL, token: "tok"}, &http.Client{Timeout: 5 * time.Second})
	m := priceServer(t, &prices.Book{}, fwd, "mba")
	if code, body := doReq(t, "GET", m.URL+"/v1/prices", ""); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := doReq(t, "PUT", m.URL+"/v1/prices/cards/zai?via=import", zaiBody); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if len(seen) != 2 || seen[0] != "GET /v1/prices Bearer tok 1" || seen[1] != "PUT /v1/prices/cards/zai?via=import Bearer tok 1" {
		t.Fatalf("%q", seen)
	}
}
