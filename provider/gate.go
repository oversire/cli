package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/wire"
)

// Limits are the rules of one gate.
type Limits struct {
	PerMinute  int
	Burst      int // 0: PerMinute
	Concurrent int
	Reserved   int           // slots that only user calls use
	MaxWait    time.Duration // a call waits for a block up to this long, else it fails; 0: fails at once
	FirstBlock time.Duration // the wait when the vendor gives no time; doubles for each strike
	MaxBlock   time.Duration // the cap of the doubled wait
	Quiet      time.Duration // the strikes start again after this time with no block
}

type BlockKind string

const (
	BlockPrimary   BlockKind = "primary"
	BlockSecondary BlockKind = "secondary"
)

// Block is a stop of all calls of one login.
type Block struct {
	Kind    BlockKind `json:"kind"`
	Since   time.Time `json:"since"`
	Until   time.Time `json:"until"`
	Strikes int       `json:"strikes"`
}

type GatesOptions struct {
	Dir     string // keeps each block over a restart; "": memory only
	Now     func() time.Time
	Sleep   func(context.Context, time.Duration) error
	OnBlock func(key string, b Block) // a block starts or gets longer
}

// Gates holds the one gate of each login.
type Gates struct {
	o     GatesOptions
	mu    sync.Mutex
	gates map[string]*Gate
}

func NewGates(o GatesOptions) *Gates {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return &Gates{o: o, gates: map[string]*Gate{}}
}

// Get gives the one gate of a login. The first call sets the limits. key holds no token.
func (g *Gates) Get(key string, l Limits) *Gate {
	g.mu.Lock()
	defer g.mu.Unlock()
	if gate := g.gates[key]; gate != nil {
		return gate
	}
	if l.Burst == 0 {
		l.Burst = l.PerMinute
	}
	gate := &Gate{
		o: g.o, key: key, limits: l,
		tokens: float64(l.Burst), filledAt: g.o.Now(),
		changed: make(chan struct{}), budgets: map[string]wire.CIBudget{},
	}
	gate.load()
	g.gates[key] = gate
	return gate
}

type GateStatus struct {
	Key     string
	Block   *Block
	Budgets map[string]wire.CIBudget // by resource: core, graphql
}

// Status gives the state of each gate, sorted by key.
func (g *Gates) Status() []GateStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]GateStatus, 0, len(g.gates))
	for key, gate := range g.gates {
		s := GateStatus{Key: key}
		if b, ok := gate.Blocked(); ok {
			s.Block = &b
		}
		gate.mu.Lock()
		s.Budgets = maps.Clone(gate.budgets)
		gate.mu.Unlock()
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b GateStatus) int { return strings.Compare(a.Key, b.Key) })
	return out
}

// Gate limits the calls of one login. A block of the vendor stops all of them.
type Gate struct {
	o      GatesOptions
	key    string
	limits Limits

	mu       sync.Mutex
	tokens   float64
	filledAt time.Time
	running  int
	users    int           // user calls in Enter
	changed  chan struct{} // closed when a parked call must look again
	block    *Block        // the newest block; after its end it keeps the strikes
	budgets  map[string]wire.CIBudget
}

// Line is the log line of one call to a vendor. It counts the waits of the call in the gate.
type Line struct {
	*obs.Work
	gate   *Gate
	read   bool
	waited time.Duration
}

// Line starts the log line of one call to the vendor. read tells that the call changes nothing.
func (g *Gate) Line(ctx context.Context, name string, read bool) (context.Context, *Line) {
	ctx, w := obs.Unit(ctx, "vendor", name)
	w.Add(slog.String("gate", g.key))
	return ctx, &Line{Work: w, gate: g, read: read}
}

// Enter is Gate.Enter. It keeps the time of the wait.
func (l *Line) Enter(ctx context.Context) (func(), error) {
	start := l.gate.o.Now()
	leave, err := l.gate.Enter(ctx)
	l.waited += l.gate.o.Now().Sub(start)
	return leave, err
}

// End writes the line. A read that works is at debug, unless it waited a second or more.
func (l *Line) End(err error) {
	if l.read && l.waited < time.Second {
		l.Read()
	}
	l.Work.End(err)
}

// Enter waits for a slot and a token, and adds the wait to the unit of ctx. Call leave after the request.
// Errors: ErrRateLimited during a block that is longer than MaxWait, and the error of ctx.
func (g *Gate) Enter(ctx context.Context) (leave func(), err error) {
	start := g.o.Now()
	defer func() { obs.Current(ctx).Add(slog.Duration("waited_ms", g.o.Now().Sub(start))) }()
	user := IsUser(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if user {
		g.users++
		defer func() {
			g.users--
			g.wake()
		}()
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		now := g.o.Now()
		var wait time.Duration
		if g.block != nil && now.Before(g.block.Until) {
			wait = g.block.Until.Sub(now)
			if wait > g.limits.MaxWait {
				return nil, RateLimited(wait)
			}
		}
		slots := g.limits.Concurrent
		if !user {
			slots -= g.limits.Reserved
		}
		if g.running >= slots || !user && g.users > 0 {
			changed := g.changed
			g.mu.Unlock()
			select {
			case <-changed:
			case <-ctx.Done():
			}
			g.mu.Lock()
			continue
		}
		if wait == 0 {
			if wait = g.take(now); wait == 0 {
				g.running++
				return g.leave, nil
			}
		}
		g.mu.Unlock()
		err := g.o.Sleep(ctx, wait)
		g.mu.Lock()
		if err != nil {
			return nil, err
		}
	}
}

// take takes one token. Else it gives the time until the next token.
func (g *Gate) take(now time.Time) time.Duration {
	perMinute := float64(g.limits.PerMinute)
	// filledAt is after now during a block.
	if d := now.Sub(g.filledAt); d > 0 {
		g.tokens = min(float64(g.limits.Burst), g.tokens+d.Minutes()*perMinute)
		g.filledAt = now
	}
	if g.tokens >= 1 {
		g.tokens--
		return 0
	}
	return time.Duration(math.Ceil((1 - g.tokens) / perMinute * float64(time.Minute)))
}

func (g *Gate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running--
	g.wake()
}

func (g *Gate) wake() {
	close(g.changed)
	g.changed = make(chan struct{})
}

// Block starts or extends a block: retryAfter, else resetAt (only for an empty quota), else the doubled wait.
func (g *Gate) Block(kind BlockKind, retryAfter time.Duration, resetAt time.Time) Block {
	b, longer := g.extend(kind, retryAfter, resetAt)
	if longer && g.o.OnBlock != nil {
		g.o.OnBlock(g.key, b)
	}
	return b
}

func (g *Gate) extend(kind BlockKind, retryAfter time.Duration, resetAt time.Time) (Block, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.o.Now()
	b := Block{Kind: kind, Since: now, Strikes: 1}
	old := g.block
	active := old != nil && now.Before(old.Until)
	switch {
	case active:
		b.Since, b.Strikes = old.Since, old.Strikes
	case old != nil && now.Sub(old.Until) < g.limits.Quiet:
		b.Strikes = old.Strikes + 1
	}
	// 1 s more: the clock of the vendor and ours differ.
	switch {
	case retryAfter > 0:
		b.Until = now.Add(retryAfter + time.Second)
	case resetAt.After(now):
		b.Until = resetAt.Add(time.Second)
	default:
		wait := g.limits.FirstBlock
		for i := 1; i < b.Strikes && wait < g.limits.MaxBlock; i++ {
			wait *= 2
		}
		b.Until = now.Add(min(wait, g.limits.MaxBlock))
	}
	if active && !b.Until.After(old.Until) {
		return *old, false
	}
	g.set(b)
	g.save()
	g.wake()
	return b, true
}

// set keeps the block and empties the bucket. The bucket fills again from the end of the block.
func (g *Gate) set(b Block) {
	g.block = &b
	g.tokens, g.filledAt = 0, b.Until
}

func (g *Gate) file() string {
	sum := sha256.Sum256([]byte(g.key))
	return filepath.Join(g.o.Dir, hex.EncodeToString(sum[:])+".json")
}

// load and save ignore errors: a lost file only loses a pause, and the vendor sends it again.
func (g *Gate) load() {
	if g.o.Dir == "" {
		return
	}
	data, err := os.ReadFile(g.file())
	var b Block
	if err == nil && json.Unmarshal(data, &b) == nil {
		g.set(b)
	}
}

func (g *Gate) save() {
	if g.o.Dir == "" {
		return
	}
	data, err := json.Marshal(g.block)
	if err == nil && os.MkdirAll(g.o.Dir, 0o700) == nil {
		_ = os.WriteFile(g.file(), data, 0o600)
	}
}

// Blocked gives the block that runs now.
func (g *Gate) Blocked() (Block, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.block == nil || !g.o.Now().Before(g.block.Until) {
		return Block{}, false
	}
	return *g.block, true
}

// Record keeps the quota of a resource.
// An older window (ResetAt) is ignored. In one window the lower Remaining wins, because answers arrive out of order.
func (g *Gate) Record(resource string, b wire.CIBudget) {
	g.mu.Lock()
	defer g.mu.Unlock()
	old, ok := g.budgets[resource]
	if ok && (b.ResetAt.Before(old.ResetAt) || b.ResetAt.Equal(old.ResetAt) && b.Remaining >= old.Remaining) {
		return
	}
	g.budgets[resource] = b
}

// HTTP sends each request through the gate. A 429 blocks the gate. The request goes again at most two times.
// When it cannot go again, the caller gets the 429.
func (g *Gate) HTTP(base HTTP) HTTP { return gatedHTTP{g, base} }

type gatedHTTP struct {
	gate *Gate
	base HTTP
}

func (h gatedHTTP) Do(req *http.Request) (answer *http.Response, failed error) {
	vendor, _, _ := strings.Cut(h.gate.key, ":")
	ctx, line := h.gate.Line(req.Context(), vendor+" "+req.Method, req.Method == http.MethodGet || req.Method == http.MethodHead)
	line.Add(slog.String("path", req.URL.Path))
	defer func() {
		err := failed
		if answer != nil {
			line.Add(slog.Int("status", answer.StatusCode))
			if left := answer.Header.Get("X-RateLimit-Remaining"); left != "" {
				line.Add(slog.String("remaining", left))
			}
			if answer.StatusCode >= 400 {
				err = fmt.Errorf("HTTP %d", answer.StatusCode)
			}
		}
		line.End(err)
	}()
	var limited *http.Response // the last 429
	for attempt := 0; ; attempt++ {
		leave, err := line.Enter(ctx)
		if err != nil {
			if limited != nil && errors.Is(err, ErrRateLimited) {
				return limited, nil
			}
			drop(limited)
			return nil, err
		}
		drop(limited)
		send := req
		if attempt > 0 && req.GetBody != nil {
			body, err := req.GetBody()
			if err != nil {
				leave()
				return nil, err
			}
			send = req.Clone(req.Context())
			send.Body = body
		}
		resp, err := h.base.Do(send)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests {
			leave()
			return resp, err
		}
		h.block(resp.Header)
		leave() // after the block, so that no parked call goes first
		if attempt == 2 || req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
			return resp, nil
		}
		limited = resp
	}
}

func (h gatedHTTP) block(header http.Header) {
	kind, resetAt := BlockSecondary, time.Time{}
	if header.Get("X-RateLimit-Remaining") == "0" {
		kind = BlockPrimary
		if unix, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			resetAt = time.Unix(unix, 0)
		}
	}
	h.gate.Block(kind, retryAfter(header), resetAt)
}

func drop(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}
