package plane_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oversire/cli/internal/adapter/plane"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/vendors"
)

// gate is a gate of one login, with a wait of maxWait.
func gate(maxWait time.Duration) *vendors.Gate {
	return vendors.NewGates(vendors.GatesOptions{}).Get("plane:acme", vendors.Limits{
		PerMinute: 60, Concurrent: 2, Reserved: 1, MaxWait: maxWait,
		FirstBlock: 15 * time.Second, MaxBlock: time.Minute, Quiet: 10 * time.Minute,
	})
}

// answers gives one status for each call and keeps the bodies of the requests.
type answers struct {
	statuses []int
	header   http.Header
	bodies   []string
}

func (a *answers) Do(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	a.bodies = append(a.bodies, string(body))
	status := a.statuses[len(a.bodies)-1]
	return &http.Response{StatusCode: status, Header: a.header, Body: io.NopCloser(strings.NewReader(strconv.Itoa(status)))}, nil
}

func TestGateHTTP(t *testing.T) {
	for name, c := range map[string]struct {
		statuses []int
		maxWait  time.Duration
		reset    time.Duration // of an empty quota
		calls    int
		status   int
		took     time.Duration
	}{
		"429 then 200":    {statuses: []int{429, 200}, maxWait: time.Minute, calls: 2, status: 200, took: 16 * time.Second},
		"three times 429": {statuses: []int{429, 429, 429}, maxWait: time.Minute, calls: 3, status: 429, took: 47 * time.Second},
		"no wait":         {statuses: []int{429}, calls: 1, status: 429},
		"empty quota":     {statuses: []int{429, 200}, maxWait: time.Minute, reset: 40 * time.Second, calls: 2, status: 200, took: 42 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base := &answers{statuses: c.statuses, header: http.Header{}}
				if c.reset > 0 {
					base.header.Set("X-RateLimit-Remaining", "0")
					base.header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(c.reset).Unix(), 10))
				}
				g := gate(c.maxWait)
				req, _ := http.NewRequest(http.MethodPost, "https://x.test/a", strings.NewReader("hello"))
				start := time.Now()
				resp, err := plane.GateHTTP(g, base).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				got, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != c.status || string(got) != strconv.Itoa(c.status) || time.Since(start) != c.took {
					t.Error(resp.StatusCode, string(got), time.Since(start))
				}
				if !slices.Equal(base.bodies, slices.Repeat([]string{"hello"}, c.calls)) {
					t.Error(base.bodies)
				}
			})
		})
	}
}

func TestGateLogsTheWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		ctx := obs.WithTrace(obs.WithLogger(t.Context(), slog.New(slog.NewTextHandler(&out, nil))), obs.NewTrace())
		base := &answers{statuses: []int{429, 200}, header: http.Header{}}
		g := gate(time.Minute)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://x.test/a?token=abc", nil)
		if _, err := plane.GateHTTP(g, base).Do(req); err != nil {
			t.Fatal(err)
		}
		// A read is at debug. It is at info here, because it waited.
		for _, want := range []string{"level=INFO", "msg=vendor", "waited_ms=16000", "path=/a ", "status=200", "trace=" + obs.Trace(ctx)} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("no %q in %q", want, out.String())
			}
		}
		if req.Header.Get("Traceparent") != "" {
			t.Error("the vendor got the trace")
		}
	})
}
