package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/server"
)

type countedCheck struct {
	r fleet.Result
	n int
}

func (f *countedCheck) Check(context.Context) (fleet.Result, error) { f.n++; return f.r, nil }

type memberHints struct{}

func (memberHints) Home() bool                  { return true }
func (memberHints) HintUpdates(context.Context) {}

func (memberHints) HintUpdate(_ context.Context, machine string) (bool, bool) {
	return machine != "gone", machine == "mba"
}

// onHome runs a route as the home does.
func onHome(h http.HandlerFunc) http.HandlerFunc { return h }

func TestUpdateRoute(t *testing.T) {
	at := time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)
	f := &countedCheck{r: fleet.Result{Latest: "0.2.2", Installed: "0.2.2"}}
	l := fleet.NewLoop(f, "0.2.1", func() time.Time { return at })
	r := server.UpdateRoutes(l, onHome)[0]
	if r.Pattern != "POST /v1/update" || r.Access != server.Member {
		t.Fatalf("%+v", r)
	}
	w := httptest.NewRecorder()
	r.Handle(w, httptest.NewRequest(http.MethodPost, "/v1/update", nil))
	var got fleet.UpdateStatus
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Installed != "0.2.2" || !got.CheckedAt.Equal(at) {
		t.Fatal(w.Body.String(), err)
	}
	select {
	case r := <-l.Installed():
		if r.Installed != "0.2.2" {
			t.Fatal(r)
		}
	default:
		t.Fatal("no restart after the install")
	}
}

func TestUpdateRouteHint(t *testing.T) {
	for _, c := range []struct {
		query  string
		status int
		own    bool // the daemon asks itself to check
	}{
		{"hint=1", http.StatusAccepted, true},
		{"machine=mba", http.StatusAccepted, false},
		{"machine=mini", http.StatusBadGateway, false},
		{"machine=gone", http.StatusNotFound, false},
	} {
		synctest.Test(t, func(t *testing.T) {
			f := &countedCheck{r: fleet.Result{Latest: "0.2.2", Installed: "0.2.2"}}
			l := fleet.NewLoop(f, "0.2.1", nil).WithGroup(memberHints{})
			w := httptest.NewRecorder()
			server.UpdateRoutes(l, onHome)[0].Handle(w, httptest.NewRequest(http.MethodPost, "/v1/update?"+c.query, nil))
			if w.Code != c.status || f.n != 0 {
				t.Error(c.query, w.Code, f.n, w.Body)
			}
			// The loop checks at once only when it has a hint.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go l.Run(ctx)
			synctest.Wait()
			if (f.n == 1) != c.own {
				t.Error(c.query, "checks", f.n)
			}
		})
	}
}
