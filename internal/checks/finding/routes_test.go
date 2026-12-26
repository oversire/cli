package finding

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
)

type homeIs struct{ base string }

func (h homeIs) MirrorHome() (string, string, bool) { return h.base, "tok", h.base == "" }
func (h homeIs) Info() (string, string)             { return "g", "mbp" }
func (h homeIs) Self() fleet.GroupMember            { return fleet.GroupMember{Machine: "mba"} }

type rig struct {
	url   string
	st    *Store
	ev    *drafts
	told  []checks.VerifyFinding
	runIn *fixedInput
}

// serve mounts the routes behind a Forward. An empty base makes this daemon home.
func serve(t *testing.T, base string) *rig {
	t.Helper()
	in := &fixedInput{runs: slowRuns(), covered: map[string]time.Time{"acme/app": t0}}
	runner, st, _, ev := newRunner(t, in, NewNoTimeout())
	rg := &rig{st: st, ev: ev, runIn: in}
	notify := func(f checks.VerifyFinding) { rg.told = append(rg.told, f) }
	runner.notify = notify
	mux := http.NewServeMux()
	fwd := webserver.NewForward(homeIs{base: base}, &http.Client{Timeout: 5 * time.Second})
	for _, r := range NewRoutes(st, runner, fwd, ev, notify).Routes() {
		mux.HandleFunc(r.Pattern, r.Handle)
	}
	hs := httptest.NewServer(mux)
	t.Cleanup(hs.Close)
	rg.url = hs.URL
	return rg
}

func (r *rig) do(t *testing.T, method, path, body string, hdr ...string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, r.url+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func TestFindingsRoutesListGetState(t *testing.T) {
	rg := serve(t, "")
	code, b := rg.do(t, "POST", "/v1/verify/findings/run", "")
	var rep Report
	json.Unmarshal(b, &rep)
	if code != 200 || rep.Opened != 1 {
		t.Fatalf("run: %d %s", code, b)
	}
	code, b = rg.do(t, "GET", "/v1/verify/findings?state=new,open&repo=acme/app", "")
	var page checks.VerifyFindingsPage
	json.Unmarshal(b, &page)
	if code != 200 || len(page.Findings) != 1 || page.LastRun == nil || page.Counts[checks.FindingNew] != 1 {
		t.Fatalf("list: %d %s", code, b)
	}
	id := page.Findings[0].ID
	if code, _ = rg.do(t, "GET", "/v1/verify/findings?limit=x", ""); code != 400 {
		t.Fatalf("bad limit: %d", code)
	}
	if code, b = rg.do(t, "GET", "/v1/verify/findings/"+id, ""); code != 200 || !strings.Contains(string(b), id) {
		t.Fatalf("get: %d %s", code, b)
	}
	if code, _ = rg.do(t, "GET", "/v1/verify/findings/vf_none", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	code, b = rg.do(t, "POST", "/v1/verify/findings/"+id+"/state", `{"state":"ignored","reason":"known"}`)
	var f checks.VerifyFinding
	json.Unmarshal(b, &f)
	if code != 200 || f.State != checks.FindingIgnored || f.ChangedBy != checks.ByHuman || len(rg.told) != 2 {
		t.Fatalf("ignore: %d %s", code, b)
	}
	last := rg.ev.rows[len(rg.ev.rows)-1]
	if last.Kind != checks.KindVerifyFindingChanged || last.ActorType != event.ActorHuman {
		t.Fatalf("event %+v", last)
	}
	code, b = rg.do(t, "POST", "/v1/verify/findings/"+id+"/state?by=agent", `{"state":"inProgress","item":"OVERSIRE-5"}`)
	json.Unmarshal(b, &f)
	if code != 200 || f.ChangedBy != checks.ByAgent || f.Item != "OVERSIRE-5" || rg.ev.rows[len(rg.ev.rows)-1].ActorType != event.ActorAgent {
		t.Fatalf("agent: %d %s", code, b)
	}
}

func TestFindingsRoutesRefuseBadChanges(t *testing.T) {
	rg := serve(t, "")
	rg.do(t, "POST", "/v1/verify/findings/run", "")
	page, _ := rg.st.List(Query{})
	path := "/v1/verify/findings/" + page.Findings[0].ID + "/state"
	n := len(rg.ev.rows)
	for name, body := range map[string]string{"fixed": `{"state":"fixed"}`, "no reason": `{"state":"ignored"}`, "unknown": `{"state":"x"}`, "json": `{`} {
		if code, b := rg.do(t, "POST", path, body); code != 400 {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	if code, _ := rg.do(t, "POST", "/v1/verify/findings/vf_none/state", `{"state":"open"}`); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if len(rg.ev.rows) != n {
		t.Fatal("a refused change wrote an event")
	}
}

func TestFindingsRoutesForwardToHome(t *testing.T) {
	home := serve(t, "")
	home.do(t, "POST", "/v1/verify/findings/run", "")
	member := serve(t, home.url)
	code, b := member.do(t, "GET", "/v1/verify/findings", "")
	var page checks.VerifyFindingsPage
	json.Unmarshal(b, &page)
	if code != 200 || len(page.Findings) != 1 {
		t.Fatalf("list: %d %s", code, b)
	}
	if p, _ := member.st.List(Query{}); len(p.Findings) != 0 {
		t.Fatal("the member read its own store")
	}
	code, _ = member.do(t, "POST", "/v1/verify/findings/"+page.Findings[0].ID+"/state", `{"state":"open"}`)
	if got, _, _ := home.st.Get(page.Findings[0].ID); code != 200 || got.State != checks.FindingOpen {
		t.Fatalf("state: %d %s", code, got.State)
	}
	if len(member.ev.rows) != 0 {
		t.Fatal("the member wrote an event")
	}
}

func TestFindingsAIRoute(t *testing.T) {
	rg := serve(t, "")
	rg.do(t, "POST", "/v1/verify/findings/run", "")
	page, _ := rg.st.List(Query{})
	id := page.Findings[0].ID
	rows, told := len(rg.ev.rows), len(rg.told)
	body := `{"week":"2026-W50","at":"2026-12-07T09:05:00Z","model":"m","findings":[{"id":"` + id + `","rank":1,"why":"w","fix":"workOrder","fixShape":"timeout"},` +
		`{"id":"vf_none","rank":2,"why":"x","fix":"item"}],"note":{"text":"a\nb","period":{"since":"2026-11-30T00:00:00Z","until":"2026-12-07T00:00:00Z"}}}`
	code, b := rg.do(t, "POST", "/v1/verify/findings/ai", body)
	if code != 200 || strings.TrimSpace(string(b)) != `{"updated":1}` {
		t.Fatalf("ai: %d %s", code, b)
	}
	if len(rg.told) != told+1 || rg.told[told].Rank != 1 || len(rg.ev.rows) != rows {
		t.Fatalf("told %d rows %d", len(rg.told)-told, len(rg.ev.rows)-rows)
	}
	for name, bad := range map[string]string{"fix": strings.Replace(body, `"workOrder"`, `"patch"`, 1), "json": `{`, "week": strings.Replace(body, "2026-W50", "W50", 1)} {
		if code, b := rg.do(t, "POST", "/v1/verify/findings/ai", bad); code != 400 {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	code, b = rg.do(t, "GET", "/v1/verify/note", "")
	var n checks.VerifyNote
	json.Unmarshal(b, &n)
	if code != 200 || n.Week != "2026-W50" || n.Text != "a\nb" || n.Since == nil {
		t.Fatalf("note: %d %s", code, b)
	}
}

func TestVerifyNoteRoute404WhenEmpty(t *testing.T) {
	rg := serve(t, "")
	if code, b := rg.do(t, "GET", "/v1/verify/note", ""); code != 404 || !strings.Contains(string(b), "no note") {
		t.Fatalf("got %d %s", code, b)
	}
}
