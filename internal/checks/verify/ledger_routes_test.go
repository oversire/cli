package verify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/app"
	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

// homeRig is a home ledger behind the ledger routes.
func homeRig(t *testing.T) (*Ledger, string) {
	t.Helper()
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mbp", home: "mbp"}
	fwd := webserver.NewForward(g, http.DefaultClient)
	srv := serve(t, NewLedgerRoutes(l, fwd, func() string { return "mbp" }, func() time.Time { return t0 }).Routes())
	return l, srv.URL
}

func call(t *testing.T, method, url, token string, body any, out any, header ...string) int {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s: %v", data, err)
		}
	}
	return resp.StatusCode
}

func TestPutOnlyByTheRunner(t *testing.T) {
	l, base := homeRig(t)
	ctx := context.Background()
	a, _ := l.Claim(ctx, claim("k", "mba"), t0)
	r := *a.Run
	r.Machine, r.State = "mba", wire.VerifyRunning
	url := base + "/v1/verify/ledger/runs/" + r.ID
	if code := call(t, "PUT", url, "tok-mbc", r, nil); code != 403 {
		t.Fatalf("third machine: %d", code)
	}
	if code := call(t, "PUT", url, "tok-mba", r, nil); code != 204 {
		t.Fatalf("runner: %d", code)
	}
	// The claimer can write a run that was placed on another machine.
	r.Machine = "mbc"
	if code := call(t, "PUT", url, "tok-mba", r, nil); code != 204 {
		t.Fatalf("claimer: %d", code)
	}
	if code := call(t, "PUT", url, "tok-mbc", r, nil); code != 204 {
		t.Fatalf("target: %d", code)
	}
	if code := call(t, "PUT", url, "app", r, nil); code != 403 {
		t.Fatalf("app: %d", code)
	}
}

func TestListHidesTheCommandFromDaemons(t *testing.T) {
	l, base := homeRig(t)
	r := run("a", "k", wire.VerifyPassed, t0)
	r.Command = "go test ./..."
	l.Merge(context.Background(), r)
	var page wire.VerifyRunsPage
	if code := call(t, "GET", base+"/v1/verify/ledger/runs", "tok-mba", nil, &page); code != 200 || len(page.Runs) != 1 || page.Runs[0].Command != "" {
		t.Fatalf("%d %+v", code, page)
	}
	page = wire.VerifyRunsPage{}
	if code := call(t, "GET", base+"/v1/verify/ledger/runs", "", nil, &page); code != 200 || page.Runs[0].Command != "go test ./..." {
		t.Fatalf("%d %+v", code, page)
	}
	// The daemon of the run itself sees its command.
	page = wire.VerifyRunsPage{}
	call(t, "GET", base+"/v1/verify/ledger/runs", "tok-mbp", nil, &page)
	if page.Runs[0].Command == "" {
		t.Fatal("the runner lost its command")
	}
}

func TestClaimRouteChecksTheMachine(t *testing.T) {
	_, base := homeRig(t)
	var a wire.VerifyClaimAnswer
	if code := call(t, "POST", base+"/v1/verify/ledger/claim", "tok-mba", claim("k", "mbc"), &a); code != 403 {
		t.Fatalf("%d", code)
	}
	if code := call(t, "POST", base+"/v1/verify/ledger/claim", "tok-mba", claim("k", "mba"), &a); code != 200 || a.State != wire.VerifyClaimClaimed {
		t.Fatalf("%d %+v", code, a)
	}
}

func TestForwardedOnMemberGives409(t *testing.T) {
	l, _ := testLedger(t)
	g := &fakeGroup{self: "mba", home: "mbp", homeBase: "http://127.0.0.1:1", homeToken: "t"}
	srv := serve(t, NewLedgerRoutes(l, webserver.NewForward(g, http.DefaultClient), func() string { return "mba" }, nil).Routes())
	if code := call(t, "GET", srv.URL+"/v1/verify/ledger/runs", "tok-mbc", nil, nil, app.ForwardedHeader, "1"); code != 409 {
		t.Fatalf("%d", code)
	}
}

func TestGetWaitsForTheEnd(t *testing.T) {
	l, base := homeRig(t)
	ctx := context.Background()
	l.Merge(ctx, run("a", "k", wire.VerifyRunning, t0))
	done := make(chan wire.VerifyRun)
	go func() {
		var r wire.VerifyRun
		call(t, "GET", base+"/v1/verify/ledger/runs/a?wait=20s", "tok-mba", nil, &r)
		done <- r
	}()
	for {
		select {
		case r := <-done:
			if r.State != wire.VerifyPassed {
				t.Fatalf("%s", r.State)
			}
			return
		default:
			l.Merge(ctx, run("a", "k", wire.VerifyPassed, t0))
		}
	}
}
