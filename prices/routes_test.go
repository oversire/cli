package prices

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

func homeMux(t *testing.T, f *bookFixture, fwd *webserver.Forward) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range webserver.PriceRoutes(f.book, fwd, func() string { return "mbp" }) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func send(t *testing.T, method, url, body string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

const zaiBody = `{"id":"zai","name":"Z.ai","rows":[{"model":"glm-5.3","validFrom":"2026-11-01","input":1,"output":3,"write5m":1,"write1h":1,"cacheRead":0.1}]}`

func TestCardRouteIDMismatch(t *testing.T) {
	srv := homeMux(t, newBook(t), nil)
	if code, body := send(t, "PUT", srv.URL+"/v1/prices/cards/zai", strings.Replace(zaiBody, `"id":"zai"`, `"id":"other"`, 1)); code != 400 {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := send(t, "PUT", srv.URL+"/v1/prices/cards/zai", zaiBody); code != 200 {
		t.Fatalf("put %d", code)
	}
	if code, _ := send(t, "PUT", srv.URL+"/v1/prices/cards/Bad_Id", zaiBody); code != 400 {
		t.Fatalf("bad id %d", code)
	}
}

func TestDeleteCardHumanOnly(t *testing.T) {
	f := newBook(t)
	srv := homeMux(t, f, nil)
	send(t, "PUT", srv.URL+"/v1/prices/cards/zai", zaiBody)
	if code, _ := send(t, "DELETE", srv.URL+"/v1/prices/cards/zai", "", server.AgentHeader, "claude/s1"); code != 403 {
		t.Fatalf("agent %d", code)
	}
	if code, _ := send(t, "DELETE", srv.URL+"/v1/prices/cards/zai", ""); code != 204 {
		t.Fatalf("person %d", code)
	}
}

func TestPutCardAgentAllowed(t *testing.T) {
	f := newBook(t)
	srv := homeMux(t, f, nil)
	if code, body := send(t, "PUT", srv.URL+"/v1/prices/cards/zai", zaiBody, server.AgentHeader, "claude/s1"); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	rows := f.events.take(t)
	if len(rows) != 1 || rows[0].ActorType != wire.ActorAgent || rows[0].Kind != wire.KindPriceChanged {
		t.Fatalf("%+v", rows)
	}
}

func TestPutCardImportAction(t *testing.T) {
	f := newBook(t)
	srv := homeMux(t, f, nil)
	if code, body := send(t, "PUT", srv.URL+"/v1/prices/cards/zai?via=import", zaiBody); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if rows := f.events.take(t); len(rows) != 1 || !strings.Contains(string(rows[0].Payload), `"imported"`) {
		t.Fatalf("%+v", rows)
	}
	if code, _ := send(t, "PUT", srv.URL+"/v1/prices/cards/zai?via=x", zaiBody); code != 400 {
		t.Fatalf("via %d", code)
	}
}

func TestCardAtDate(t *testing.T) {
	srv := homeMux(t, newBook(t), nil)
	body := `{"id":"zai","name":"Z.ai","rows":[
		{"model":"glm-5.3","validFrom":"2026-11-01","input":1,"output":1,"write5m":1,"write1h":1,"cacheRead":1},
		{"model":"glm-5.3","validFrom":"2026-12-10","input":2,"output":2,"write5m":2,"write1h":2,"cacheRead":2}]}`
	send(t, "PUT", srv.URL+"/v1/prices/cards/zai", body)
	code, out := send(t, "GET", srv.URL+"/v1/prices/cards/zai?at=2026-12-09", "")
	var v wire.RateCardView
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 200 || len(v.InForce) != 1 || v.InForce[0].Input != 1 {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := send(t, "GET", srv.URL+"/v1/prices/cards/zai?at=yesterday", ""); code != 400 {
		t.Fatalf("bad at %d", code)
	}
	if code, _ := send(t, "GET", srv.URL+"/v1/prices/cards/nope", ""); code != 404 {
		t.Fatalf("missing %d", code)
	}
}

func TestAccountPriceRoute(t *testing.T) {
	f := newBook(t, "claude:personal")
	srv := homeMux(t, f, nil)
	put := `{"account":"claude:personal","kind":"subscription","fee":200,"renewDay":3}`
	if code, body := send(t, "PUT", srv.URL+"/v1/agent-accounts/claude:personal/price", put); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	code, out := send(t, "GET", srv.URL+"/v1/agent-accounts/claude:personal/price", "")
	var v wire.AccountPriceView
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != 200 || v.Pricing.Kind != wire.PricingSubscription || v.Factor == nil {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := send(t, "PUT", srv.URL+"/v1/agent-accounts/claude:personal/price", strings.Replace(put, "claude:personal", "claude:other", 1)); code != 400 {
		t.Fatalf("mismatch %d", code)
	}
	if code, _ := send(t, "GET", srv.URL+"/v1/agent-accounts/claude:nobody/price", ""); code != 404 {
		t.Fatalf("missing %d", code)
	}
}

type homeAt struct{ base string }

func (h homeAt) MirrorHome() (string, string, bool) { return h.base, "tok", false }
func (h homeAt) Info() (string, string)             { return "g", "mbp" }
func (h homeAt) Self() wire.GroupMember             { return wire.GroupMember{Machine: "mba"} }

func TestPricesRouteForwardsOnMember(t *testing.T) {
	f := newBook(t)
	var seen []string
	home := homeMux(t, f, nil)
	spy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+r.Header.Get(server.ForwardedHeader))
		req, _ := http.NewRequest(r.Method, home.URL+r.URL.RequestURI(), r.Body)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(spy.Close)
	mem := &Book{}
	mux := http.NewServeMux()
	for _, r := range webserver.PriceRoutes(mem, webserver.NewForward(homeAt{spy.URL}, &http.Client{Timeout: 5 * time.Second}), func() string { return "mba" }) {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	m := httptest.NewServer(mux)
	t.Cleanup(m.Close)
	if code, body := send(t, "GET", m.URL+"/v1/prices", ""); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := send(t, "PUT", m.URL+"/v1/prices/cards/zai?via=import", zaiBody); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if len(seen) != 2 || seen[0] != "GET /v1/prices Bearer tok 1" || seen[1] != "PUT /v1/prices/cards/zai?via=import Bearer tok 1" {
		t.Fatalf("%q", seen)
	}
}
