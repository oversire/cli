package fleet_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/peer"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
)

// cloudRig is a home log and a cloud: a second log behind the real store routes. The transport calls them in memory.
type cloudRig struct {
	t           *testing.T
	home, cloud *fleet.Records
	handler     http.Handler
	mu          sync.Mutex // calls and down, which Run reads on its own goroutine
	db          *store.DB
	device      string // "": no account
	token       string
	calls       []string
	applied     int // the OnApply calls of the home
	// fake answers in place of the cloud when it gives true.
	fake func(w http.ResponseWriter, r *http.Request, body string) bool
	down bool
	sync *fleet.CloudSync
}

func newCloudRig(t *testing.T) *cloudRig {
	t.Helper()
	db := fleettest.DB(t, t.TempDir())
	r := &cloudRig{t: t, home: fleet.NewRecords(db, nil, func() time.Time { return start }), cloud: openLog(t, nil), db: db,
		device: "d1", token: "secret-token"}
	r.handler = storeHandler(t, r.cloud, &fakeGroup{g: fleet.Group{ID: "g", Home: "cloud"}, self: "cloud"})
	r.home.OnApply(func([]fleet.StoreOp, int) { r.applied++ })
	r.start()
	return r
}

// start makes the sync, as a start of the daemon.
func (r *cloudRig) start() {
	r.sync = fleet.NewCloudSync(fleet.CloudOptions{Log: r.home, DB: r.db, Remote: peer.New(&http.Client{Transport: r}), Now: time.Now,
		Logger: slog.New(slog.DiscardHandler),
		Account: func(context.Context) (string, string, string, bool) {
			return "https://cloud.test", r.device, r.token, r.device != ""
		}})
}

func (r *cloudRig) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	r.mu.Lock()
	if req.Method == http.MethodGet {
		r.calls = append(r.calls, "GET "+req.URL.Query().Get("after"))
	} else {
		r.calls = append(r.calls, "POST")
	}
	down := r.down
	r.mu.Unlock()
	if down {
		return nil, errors.New("no network")
	}
	w := httptest.NewRecorder()
	if r.fake == nil || !r.fake(w, req, string(body)) {
		r.handler.ServeHTTP(w, req)
	}
	return w.Result(), nil
}

// round does one round and gives its calls.
func (r *cloudRig) round() []string {
	r.calls = nil
	r.sync.CatchUp(r.t.Context())
	return r.calls
}

func (r *cloudRig) state(want string) {
	r.t.Helper()
	if s := r.sync.Status(); s.State != want {
		r.t.Fatalf("state %q (%s), want %q", s.State, s.Error, want)
	}
}

func pin(id string, ms int64, device string) fleet.StoreOp {
	return fleet.StoreOp{Schema: fleet.StoreSchema, Collection: "pins", ID: id, Op: fleet.StorePut, Device: device,
		HLC: hlc(ms, 0, device), Record: []byte(`{"by":"` + device + `"}`)}
}

func unpin(id string, ms int64, device string) fleet.StoreOp {
	op := pin(id, ms, device)
	op.Op, op.Record = fleet.StoreDelete, nil
	return op
}

func in(collection string, op fleet.StoreOp) fleet.StoreOp {
	op.Collection = collection
	return op
}

// has compares the live records of a collection: "id=device of the record".
func has(t *testing.T, l *fleet.Records, collection string, want ...string) {
	t.Helper()
	recs, err := l.Records(collection)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		got = append(got, id+"="+strings.TrimSuffix(strings.TrimPrefix(string(recs[id]), `{"by":"`), `"}`))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s: got %q, want %q", collection, got, want)
	}
}

func TestCloudSync(t *testing.T) {
	credits := func(t *testing.T) fleet.StoreOp {
		op := in("billing", pin("credits", 1, "hub"))
		op.Record = fixture(t, "billing-state", "minimal.json")
		return op
	}
	tests := map[string]func(t *testing.T, r *cloudRig){
		"a write of the home arrives, and an idle round sends nothing": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.home, pin("a", 1, "mbp"))
			r.round()
			has(t, r.cloud, "pins", "a=mbp")
			r.state("ok")
			r.round() // it reads the own write back
			if calls := r.round(); !slices.Equal(calls, []string{"GET 1"}) {
				t.Fatal(calls)
			}
			saved, err := r.db.Docs("fleet.cloudsync").All(t.Context())
			if err != nil || len(saved) != 1 || strings.Contains(string(saved[0].Body), r.token) {
				t.Fatal("the document holds no token", err, saved)
			}
		},
		"a write of the cloud arrives, and OnApply runs": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.cloud, pin("a", 1, "mba"))
			r.round()
			has(t, r.home, "pins", "a=mba")
			if r.applied != 1 {
				t.Fatal(r.applied)
			}
		},
		"the newest write of one record wins on both sides": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.home, pin("a", 1, "mbp"), pin("b", 2, "mbp"))
			mustApply(t, r.cloud, pin("a", 2, "mba"), pin("b", 1, "mba"))
			r.round()
			for _, l := range []*fleet.Records{r.home, r.cloud} {
				has(t, l, "pins", "a=mba", "b=mbp")
			}
		},
		"a delete goes both ways": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.home, pin("a", 1, "mbp"), pin("b", 1, "mbp"))
			r.round()
			mustApply(t, r.home, unpin("a", 2, "mbp"))
			mustApply(t, r.cloud, unpin("b", 2, "mba"))
			r.round()
			has(t, r.home, "pins")
			has(t, r.cloud, "pins")
		},
		"a collection of the home stays on the home": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.home, in("read-marks", pin("a", 1, "mbp")))
			mustApply(t, r.cloud, in("agents", pin("b", 1, "mba")))
			r.round()
			has(t, r.cloud, "read-marks")
			has(t, r.home, "agents")
		},
		"a record that only the hub writes comes down and never goes up": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.cloud, credits(t))
			r.round()
			if _, ok, _ := r.home.Record("billing", "credits"); !ok {
				t.Fatal("no record")
			}
			mustApply(t, r.home, in("billing", pin("credits", 2, "mbp")))
			if calls := r.round(); slices.Contains(calls, "POST") {
				t.Fatal(calls)
			}
		},
		"a collection of a newer cloud is skipped": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.cloud, in("future-things", pin("a", 1, "hub")), pin("b", 1, "mba"))
			r.round()
			has(t, r.home, "future-things")
			has(t, r.home, "pins", "b=mba")
			r.state("ok")
		},
		"a stop between two pages goes on at the next start": func(t *testing.T, r *cloudRig) {
			var ops []fleet.StoreOp
			for i := range fleet.StorePageLimit + 1 {
				ops = append(ops, pin(fmt.Sprintf("p%d", i), 1, "mba"))
			}
			mustApply(t, r.cloud, ops...)
			r.fake = func(w http.ResponseWriter, req *http.Request, _ string) bool {
				if req.URL.Query().Get("after") == "0" {
					return false
				}
				w.WriteHeader(http.StatusBadGateway)
				return true
			}
			r.round()
			r.state("offline")
			r.fake = nil
			r.start()
			if calls := r.round(); calls[0] != fmt.Sprintf("GET %d", fleet.StorePageLimit) {
				t.Fatal(calls)
			}
			if recs, _ := r.home.Records("pins"); len(recs) != fleet.StorePageLimit+1 {
				t.Fatal(len(recs))
			}
		},
		"reset: the home drops what the cloud forgot, and keeps what is new here": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.cloud, pin("gone", 1, "mba"), pin("kept", 1, "mba"), credits(t))
			r.round()
			mustApply(t, r.cloud, unpin("gone", 2, "mba"), in("billing", unpin("credits", 2, "hub")))
			if err := r.cloud.Prune(start.Add(fleet.TombstoneTTL + time.Hour)); err != nil {
				t.Fatal(err)
			}
			mustApply(t, r.home, pin("unsent", 1, "mbp"))
			// An app writes after the send of the reset and before its read.
			r.fake = func(_ http.ResponseWriter, req *http.Request, _ string) bool {
				if req.URL.Query().Get("after") == "0" {
					mustApply(t, r.home, pin("late", 1, "mbp"))
				}
				return false
			}
			r.round()
			has(t, r.home, "pins", "kept=mba", "late=mbp", "unsent=mbp")
			has(t, r.cloud, "pins", "kept=mba", "late=mbp", "unsent=mbp")
			has(t, r.home, "billing")
		},
		"reset: an empty answer of the cloud drops nothing": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.cloud, pin("gone", 1, "mba"), pin("kept", 1, "mba"))
			r.round()
			mustApply(t, r.cloud, unpin("gone", 2, "mba"))
			if err := r.cloud.Prune(start.Add(fleet.TombstoneTTL + time.Hour)); err != nil {
				t.Fatal(err)
			}
			r.fake = func(_ http.ResponseWriter, req *http.Request, _ string) bool {
				return req.URL.Query().Get("after") == "0"
			}
			r.round()
			has(t, r.home, "pins", "gone=mba", "kept=mba")
			r.state("offline")
		},
		"the cloud refuses one record of three": func(t *testing.T, r *cloudRig) {
			r.fake = func(w http.ResponseWriter, req *http.Request, body string) bool {
				if req.Method != http.MethodPost || !strings.Contains(body, `"bad"`) {
					return false
				}
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			mustApply(t, r.home, pin("a", 1, "mbp"), pin("bad", 1, "mbp"), pin("c", 1, "mbp"))
			r.round()
			has(t, r.cloud, "pins", "a=mbp", "c=mbp")
			r.state("ok")
			if s := r.sync.Status(); !slices.Equal(s.Refused, []string{"pins/bad"}) {
				t.Fatal(s.Refused)
			}
			if calls := r.round(); slices.Contains(calls, "POST") {
				t.Fatal("it goes again only at a start", calls)
			}
			r.fake = nil
			r.start()
			r.round()
			has(t, r.cloud, "pins", "a=mbp", "bad=mbp", "c=mbp")
			if s := r.sync.Status(); len(s.Refused) != 0 {
				t.Fatal(s.Refused)
			}
		},
		"another device starts at 0": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.home, pin("a", 1, "mbp"))
			r.round()
			r.device = "d2"
			if calls := r.round(); !slices.Equal(calls, []string{"GET 0", "POST"}) {
				t.Fatal(calls)
			}
		},
		"with no account there is no call": func(t *testing.T, r *cloudRig) {
			r.device = ""
			mustApply(t, r.home, pin("a", 1, "mbp"))
			if calls := r.round(); len(calls) != 0 {
				t.Fatal(calls)
			}
			r.state("off")
		},
		"the answers of the cloud give the state": func(t *testing.T, r *cloudRig) {
			mustApply(t, r.home, pin("a", 1, "mbp"))
			for code, want := range map[int]string{401: "signedOut", 402: "plan", 403: "signedOut", 429: "offline"} {
				r.fake = func(w http.ResponseWriter, _ *http.Request, _ string) bool {
					w.WriteHeader(code)
					fmt.Fprintf(w, `{"error":"no for %s"}`, r.token)
					return true
				}
				r.round()
				r.state(want)
				if s := r.sync.Status(); s.Waiting != 1 || strings.Contains(s.Error, r.token) {
					t.Fatal(s.Waiting, s.Error)
				}
			}
		},
	}
	for name, run := range tests {
		t.Run(name, func(t *testing.T) { run(t, newCloudRig(t)) })
	}
}

func TestCloudSyncWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newCloudRig(t)
		var answer int // 0: the cloud answers
		r.fake = func(w http.ResponseWriter, _ *http.Request, _ string) bool {
			if answer == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "120")
			}
			if answer != 0 {
				w.WriteHeader(answer)
			}
			return answer != 0
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		// set changes what a later round reads. A timer starts that round, and a timer gives the race detector no
		// order after the writes of the test. The lock gives it.
		set := func(change func()) {
			r.mu.Lock()
			defer r.mu.Unlock()
			change()
		}
		// after gives the number of calls after d.
		after := func(d time.Duration, want int) {
			t.Helper()
			time.Sleep(d)
			synctest.Wait()
			if len(r.calls) != want {
				t.Fatalf("got %q, want %d calls", r.calls, want)
			}
			set(func() { r.calls = nil })
		}
		answer = http.StatusUnauthorized
		go func() { defer close(done); _ = r.sync.Run(ctx) }()
		defer func() { cancel(); <-done }()
		after(0, 1)
		r.sync.Kick() // the same account waits one hour
		after(time.Hour-time.Second, 0)
		after(time.Second, 1)

		r.token, answer = "another-token", http.StatusTooManyRequests // a new sign-in ends the wait
		r.sync.Kick()
		after(fleet.CloudSoon, 1)
		after(2*time.Minute-time.Second, 0)
		set(func() { answer, r.down = 0, true })
		after(time.Second, 1)
		after(2*time.Second-time.Millisecond, 0) // the second error in a row waits longer
		set(func() { r.down = false })
		after(time.Millisecond, 1)
		r.sync.Kick()
		r.sync.Kick()
		after(fleet.CloudSoon-time.Millisecond, 0)
		after(time.Millisecond, 1)

		// With no answer at all, CatchUp ends with its own limit, and with the context of the lease.
		cancel()
		<-done
		o := r.sync.Options()
		o.Remote = peer.New(&http.Client{Transport: hang{}})
		silent := fleet.NewCloudSync(o)
		began := time.Now()
		silent.CatchUp(t.Context())
		if time.Since(began) != fleet.CloudStart || silent.Status().State != "offline" {
			t.Fatal(time.Since(began), silent.Status())
		}
		short, stop := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, stop)
		began = time.Now()
		silent.CatchUp(short)
		if time.Since(began) != time.Second {
			t.Fatal(time.Since(began))
		}
	})
}

// hang is a cloud that does not answer.
type hang struct{}

func (hang) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}
