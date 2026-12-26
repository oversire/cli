// Package arbor keeps the Arbor hub of the daemon and gives its addresses (OVERSIRE-1062).
// The daemon runs the shared hub of the machine when no hub runs, or uses the hub that runs.
// It adds the review folders of the machine and never stops a hub of another owner.
package arbor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/arbor/hub"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	// MinVersion is the first Arbor release with the hub. A hub of another owner below it gets the state old.
	MinVersion = "0.3.0"

	hubOwner        = "oversire"
	tick            = time.Minute
	startWait       = 5 * time.Second
	startPoll       = 50 * time.Millisecond
	findPoll        = 250 * time.Millisecond
	healthTimeout   = time.Second
	maxSettingsBody = 4 << 10
)

// Client is the consumer side of the Arbor hub client (hub.Client). Tests give a fake.
type Client interface {
	Find(ctx context.Context) (hub.Info, error)
	Health(ctx context.Context, i hub.Info) (hub.Health, error)
	Workspaces(ctx context.Context, i hub.Info) ([]hub.Workspace, error)
	AddWorkspace(ctx context.Context, i hub.Info, path string) (hub.Added, error)
}

// NewHubClient makes the client of the hub of an Arbor folder. Empty arborHome uses ARBOR_HOME of the env.
func NewHubClient(arborHome string) (Client, error) {
	return hub.NewClient(arborHome, os.Getenv)
}

// Rows writes the event rows of the daemon (capture.Writer).
type Rows interface {
	AddFor(ctx context.Context, s wire.DaemonSession, d wire.EventDraft)
}

// Options is the config of a keeper.
type Options struct {
	Paths     config.Paths
	Override  bool // config.Home() != "": a test daemon
	Folders   func(context.Context) []string
	Run       func(ctx context.Context, o hub.Options) error
	NewClient func(arborHome string) (Client, error)
	Exe       string
	Rows      Rows
	Machine   string
	Now       func() time.Time
	Log       *slog.Logger
}

type ownHub struct {
	cancel  context.CancelFunc
	done    chan error
	started time.Time
}

// Keeper keeps the Arbor hub of the daemon and its state.
type Keeper struct {
	o Options

	passMu sync.Mutex // one pass at a time
	cfgMu  sync.Mutex // one writer of config.json

	mu      sync.Mutex
	state   wire.ArborState
	added   map[string]bool
	hubPid  int
	own     *ownHub
	nextTry time.Time
	fails   int
	kick    chan struct{}
}

// NewKeeper makes a keeper. Nil Run, NewClient, Now and Log take their real values.
func NewKeeper(o Options) *Keeper {
	if o.Run == nil {
		o.Run = hub.Run
	}
	if o.NewClient == nil {
		o.NewClient = NewHubClient
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Keeper{
		o: o,
		state: wire.ArborState{
			State: wire.ArborOff, MinVersion: MinVersion, Workspaces: []string{}, Folders: []string{},
		},
		added: map[string]bool{},
		kick:  make(chan struct{}, 1),
	}
}

// AtLeast tells if a version is min or later. It compares dotted numbers with no v. dev is always enough.
func AtLeast(version, min string) bool {
	if version == "dev" || min == "dev" || min == "" {
		return true
	}
	a, ok := versionParts(version)
	if !ok {
		return false
	}
	b, ok := versionParts(min)
	if !ok {
		return true
	}
	for i := 0; i < max(len(a), len(b)); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}

func versionParts(s string) ([]int, bool) {
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexAny(s, "-+ "); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return nil, false
	}
	fields := strings.Split(s, ".")
	out := make([]int, len(fields))
	for i, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || n < 0 {
			return nil, false
		}
		out[i] = n
	}
	return out, true
}

// Covered tells if a workspace is root or holds it. It compares whole path parts: /a holds /a/b, not /ab.
func Covered(root string, workspaces []string) bool {
	root = filepath.Clean(root)
	for _, w := range workspaces {
		w = filepath.Clean(w)
		if w == root {
			return true
		}
		if w == string(filepath.Separator) || strings.HasPrefix(root, w+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// now gives the time of the keeper clock.
func (k *Keeper) now() time.Time { return k.o.Now() }

// State gives the last state of the keeper.
func (k *Keeper) State() wire.ArborState {
	k.mu.Lock()
	defer k.mu.Unlock()
	return cloneState(k.state)
}

func cloneState(s wire.ArborState) wire.ArborState {
	s.Workspaces = append([]string{}, s.Workspaces...)
	s.Folders = append([]string{}, s.Folders...)
	if s.CheckedAt != nil {
		t := *s.CheckedAt
		s.CheckedAt = &t
	}
	return s
}

// Info gives the four public fields of the state for DaemonInfo.Arbor. It is never nil.
func (k *Keeper) Info() *wire.ArborInfo {
	s := k.State()
	return &wire.ArborInfo{State: s.State, Version: s.Version, Loopback: s.Loopback, Tailnet: s.Tailnet}
}

// Kick asks the keeper to run a pass now. It never waits.
func (k *Keeper) Kick() {
	select {
	case k.kick <- struct{}{}:
	default:
	}
}

// Run gives one pass at the start, then one each minute, at each Kick, and when the own hub ends.
// It returns only when ctx ends, after it stops the own hub and waits for it.
func (k *Keeper) Run(ctx context.Context) error {
	defer k.stopOwn()
	_ = k.pass(ctx, "")
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		var ownDone <-chan error
		k.mu.Lock()
		if k.own != nil {
			ownDone = k.own.done
		}
		k.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			_ = k.pass(ctx, "")
		case <-k.kick:
			_ = k.pass(ctx, "")
		case err := <-ownDone:
			k.ownEnded(err)
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// Sync runs one pass now, with no wait for nextTry. The error of the pass is also in the state.
func (k *Keeper) Sync(ctx context.Context) (wire.ArborState, error) {
	err := k.pass(ctx, "sync")
	return k.State(), err
}

func (k *Keeper) pass(ctx context.Context, trigger string) error {
	k.passMu.Lock()
	defer k.passMu.Unlock()

	now := k.now()
	prev := k.State()
	cfg, _, err := k.o.Paths.LoadConfig()
	if err != nil {
		return k.passFailed(err, now)
	}
	if !cfg.ArborOn(k.o.Override) {
		k.stopOwn()
		k.setState(wire.ArborState{
			State: wire.ArborOff, Enabled: false, MinVersion: MinVersion,
			Workspaces: []string{}, Folders: []string{}, CheckedAt: &now,
		}, 0, true)
		return nil
	}
	client, err := k.o.NewClient(cfg.ArborHome())
	if err != nil {
		if errors.Is(err, hub.ErrUnsupported) {
			k.stopOwn()
			k.setState(wire.ArborState{
				State: wire.ArborUnsupported, Enabled: true, MinVersion: MinVersion,
				Workspaces: []string{}, Folders: []string{}, CheckedAt: &now,
			}, 0, true)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return k.passFailed(err, now)
	}

	info, ferr := client.Find(ctx)
	switch {
	case errors.Is(ferr, hub.ErrNoHub):
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if k.ownAlive() {
			return nil
		}
		if trigger != "sync" && !k.nextTry.IsZero() && now.Before(k.nextTry) {
			return nil
		}
		startTrigger := trigger
		if startTrigger == "" {
			switch {
			case k.failureCount() > 0:
				startTrigger = "retry"
			case prev.Pid > 0 && prev.Owner != "" && prev.Owner != hubOwner:
				startTrigger = "takeover"
			default:
				startTrigger = "boot"
			}
		}
		if err := k.startOwn(cfg, now); err != nil {
			return k.passFailed(err, now)
		}
		var ok bool
		info, ok, err = k.waitOwn(ctx, client)
		if err != nil {
			return k.passFailed(err, now)
		}
		if !ok {
			// Another process won the lock. No row and no failed state: the next pass uses that hub.
			k.Kick()
			return nil
		}
		k.rowStarted(ctx, now, info, startTrigger)
	case ferr != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return k.passFailed(ferr, now)
	}

	// A hub runs.
	owner := info.Owner
	if owner != hubOwner {
		hctx, cancel := context.WithTimeout(ctx, healthTimeout)
		_, herr := client.Health(hctx, info)
		cancel()
		if herr != nil {
			msg := fmt.Sprintf("The Arbor hub (pid %d) does not answer.", info.PID)
			k.setState(wire.ArborState{
				State: wire.ArborFailed, Enabled: true, MinVersion: MinVersion,
				Owner: owner, Pid: info.PID, Version: info.Version,
				Workspaces: []string{}, Folders: []string{}, Error: msg, CheckedAt: &now,
			}, 0, true)
			return errors.New(msg)
		}
		if !AtLeast(info.Version, MinVersion) {
			folders := k.folders(ctx)
			k.setState(wire.ArborState{
				State: wire.ArborOld, Enabled: true, MinVersion: MinVersion,
				Owner: owner, Pid: info.PID, Version: info.Version,
				Loopback: info.Loopback(), Tailnet: info.Tailnet(),
				Workspaces: []string{}, Folders: folders, CheckedAt: &now,
			}, 0, true)
			return nil
		}
	}

	folders := k.folders(ctx)
	k.mu.Lock()
	samePid := info.PID != 0 && k.hubPid == info.PID
	k.mu.Unlock()
	var wsRoots []string
	var hubErr string
	if samePid {
		k.mu.Lock()
		wsRoots = append([]string{}, k.state.Workspaces...)
		k.mu.Unlock()
	} else {
		list, werr := client.Workspaces(ctx, info)
		if werr != nil {
			k.o.Log.Warn("arbor: read the workspaces", "err", werr)
			hubErr = werr.Error()
		}
		for _, w := range list {
			wsRoots = append(wsRoots, w.Root)
		}
		if wsRoots == nil {
			wsRoots = []string{}
		}
		slices.Sort(wsRoots)
		wsRoots = slices.Compact(wsRoots)
		k.mu.Lock()
		k.hubPid = info.PID
		k.added = map[string]bool{}
		k.mu.Unlock()
	}

	var addErr string
	for i, folder := range folders {
		k.mu.Lock()
		done := k.added[folder]
		k.mu.Unlock()
		if done || Covered(folder, wsRoots) {
			continue
		}
		added, aerr := client.AddWorkspace(ctx, info, folder)
		if aerr != nil {
			k.o.Log.Warn("arbor: add a folder", "err", aerr)
			addErr = aerr.Error()
			continue
		}
		k.mu.Lock()
		k.added[folder] = true
		k.mu.Unlock()
		if added.Added {
			root := added.Root
			if root != "" && !slices.Contains(wsRoots, root) {
				wsRoots = append(wsRoots, root)
				slices.Sort(wsRoots)
			}
			if root == "" {
				root = folder
			}
			k.rowWorkspaceAdded(ctx, now, i, root, len(added.TakenIn))
		}
	}

	st := wire.ArborState{
		State: wire.ArborRunning, Enabled: true, MinVersion: MinVersion,
		Version: info.Version, Loopback: info.Loopback(), Tailnet: info.Tailnet(),
		Owner: info.Owner, Pid: info.PID, Home: cfg.ArborHome(),
		Workspaces: wsRoots, Folders: folders, CheckedAt: &now,
	}
	if addErr != "" {
		st.Error = addErr
	} else if hubErr != "" {
		st.Error = hubErr
	}
	k.mu.Lock()
	k.fails = 0
	k.nextTry = time.Time{}
	k.state = st
	if k.hubPid == 0 {
		k.hubPid = info.PID
	}
	k.mu.Unlock()
	return nil
}

// startOwn starts hub.Run in a goroutine with a child context of the keeper.
func (k *Keeper) startOwn(cfg config.Config, now time.Time) error {
	if k.o.Exe == "" {
		return errors.New("The daemon cannot find the path of its own executable.")
	}
	hctx, cancel := context.WithCancel(context.Background())
	own := &ownHub{cancel: cancel, done: make(chan error, 1), started: now}
	opts := hub.Options{
		Home: cfg.ArborHome(), Owner: hubOwner,
		Worker: []string{k.o.Exe, "arbor", "worker"},
		Logger: k.o.Log.With("source", "arbor"),
	}
	k.mu.Lock()
	k.own = own
	k.state = wire.ArborState{
		State: wire.ArborStarting, Enabled: true, MinVersion: MinVersion,
		Workspaces: []string{}, Folders: []string{}, CheckedAt: &now,
	}
	k.mu.Unlock()
	go func() {
		var err error
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("the Arbor hub panicked: %v", r)
			}
			own.done <- err
			close(own.done)
		}()
		err = k.o.Run(hctx, opts)
	}()
	return nil
}

// waitOwn waits for the own hub to answer as this process for at most startWait.
// ok is false when the own hub ended with ErrHubRunning (another process won the lock).
func (k *Keeper) waitOwn(ctx context.Context, client Client) (hub.Info, bool, error) {
	k.mu.Lock()
	own := k.own
	k.mu.Unlock()
	if own == nil {
		return hub.Info{}, false, errors.New("The Arbor hub did not start.")
	}
	deadline := time.Now().Add(startWait)
	for {
		select {
		case err := <-own.done:
			k.clearOwn(own)
			k.Kick()
			if errors.Is(err, hub.ErrHubRunning) {
				return hub.Info{}, false, nil
			}
			if err == nil {
				return hub.Info{}, false, errors.New("The Arbor hub stopped.")
			}
			return hub.Info{}, false, err
		default:
		}
		if ctx.Err() != nil {
			k.stopOwn()
			return hub.Info{}, false, ctx.Err()
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			k.stopOwn()
			return hub.Info{}, false, errors.New("The Arbor hub did not answer in 5 s.")
		}
		callWait := min(wait, findPoll)
		fctx, cancel := context.WithTimeout(ctx, callWait)
		info, err := client.Find(fctx)
		cancel()
		if err == nil && info.Owner == hubOwner && info.PID == os.Getpid() {
			return info, true, nil
		}
		select {
		case <-ctx.Done():
			k.stopOwn()
			return hub.Info{}, false, ctx.Err()
		case <-time.After(startPoll):
		}
	}
}

// ownAlive tells if this keeper started a hub that has not ended.
func (k *Keeper) ownAlive() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.own != nil
}

func (k *Keeper) failureCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.fails
}

// ownEnded handles the end of the own hub after a pass, while the keeper is on.
func (k *Keeper) ownEnded(err error) {
	k.mu.Lock()
	own := k.own
	if own == nil {
		k.mu.Unlock()
		return
	}
	k.own = nil
	k.hubPid = 0
	k.added = map[string]bool{}
	k.mu.Unlock()
	if errors.Is(err, hub.ErrHubRunning) {
		k.Kick()
		return
	}
	now := k.now()
	prev := k.State()
	if err == nil {
		err = errors.New("The Arbor hub stopped.")
	}
	prev.State = wire.ArborFailed
	prev.Error = err.Error()
	prev.CheckedAt = &now
	prev.Version, prev.Loopback, prev.Tailnet, prev.Owner, prev.Pid, prev.Home = "", "", "", "", 0, ""
	prev.Workspaces = []string{}
	k.mu.Lock()
	k.fails++
	if k.fails < 1 {
		k.fails = 1
	}
	next := now.Add(backoff(k.fails))
	k.nextTry = next
	k.state = prev
	k.mu.Unlock()
}

func (k *Keeper) clearOwn(own *ownHub) {
	k.mu.Lock()
	if k.own == own {
		k.own = nil
		k.hubPid = 0
		k.added = map[string]bool{}
	}
	k.mu.Unlock()
}

// stopOwn stops the own hub, when one runs, and waits for it. It never touches a hub of another owner.
func (k *Keeper) stopOwn() {
	k.mu.Lock()
	own := k.own
	k.own = nil
	k.hubPid = 0
	k.added = map[string]bool{}
	k.mu.Unlock()
	if own == nil {
		return
	}
	own.cancel()
	<-own.done
}

// passFailed sets the failed state, increases the failure count and sets the next try.
func (k *Keeper) passFailed(err error, now time.Time) error {
	prev := k.State()
	prev.State = wire.ArborFailed
	prev.Enabled = true
	if prev.MinVersion == "" {
		prev.MinVersion = MinVersion
	}
	prev.Error = err.Error()
	prev.CheckedAt = &now
	prev.Version, prev.Loopback, prev.Tailnet, prev.Owner, prev.Pid = "", "", "", "", 0
	prev.Workspaces = []string{}
	if prev.Folders == nil {
		prev.Folders = []string{}
	}
	k.mu.Lock()
	k.fails++
	next := now.Add(backoff(k.fails))
	k.nextTry = next
	k.hubPid = 0
	k.added = map[string]bool{}
	k.state = prev
	k.mu.Unlock()
	return err
}

func backoff(fails int) time.Duration {
	switch {
	case fails <= 1:
		return time.Minute
	case fails == 2:
		return 5 * time.Minute
	default:
		return 15 * time.Minute
	}
}

// setState writes s, and resets the hub pid and added map when reset is true.
func (k *Keeper) setState(s wire.ArborState, pid int, reset bool) {
	k.mu.Lock()
	k.state = s
	if reset {
		k.hubPid = pid
		k.added = map[string]bool{}
		k.fails = 0
		k.nextTry = time.Time{}
	}
	k.mu.Unlock()
}

func (k *Keeper) folders(ctx context.Context) []string {
	if k.o.Folders == nil {
		return []string{}
	}
	out := k.o.Folders(ctx)
	if len(out) == 0 {
		return []string{}
	}
	out = append([]string{}, out...)
	slices.Sort(out)
	return slices.Compact(out)
}

func (k *Keeper) rowStarted(ctx context.Context, now time.Time, info hub.Info, trigger string) {
	if k.o.Rows == nil {
		return
	}
	p := map[string]any{"version": info.Version, "trigger": trigger}
	if info.PID > 0 {
		p["pid"] = info.PID
	}
	payload, _ := json.Marshal(p)
	d := wire.EventDraft{
		ID: fmt.Sprintf("arbor:started:%s:%d", k.o.Machine, now.UnixMilli()), At: now,
		Kind: wire.KindArborStarted, Machine: k.o.Machine, ActorType: wire.ActorSystem, Actor: "arbor-keeper", Via: "daemon",
		Summary: fmt.Sprintf("Arbor %s hub started on %s", info.Version, k.o.Machine), Payload: payload,
	}
	k.o.Rows.AddFor(ctx, wire.DaemonSession{}, d)
}

func (k *Keeper) rowWorkspaceAdded(ctx context.Context, now time.Time, index int, root string, took int) {
	if k.o.Rows == nil {
		return
	}
	payload, _ := json.Marshal(map[string]any{"root": root, "took": took})
	d := wire.EventDraft{
		ID: fmt.Sprintf("arbor:workspace:%s:%d:%d", k.o.Machine, now.UnixMilli(), index), At: now,
		Kind: wire.KindArborWorkspaceAdded, Machine: k.o.Machine, ActorType: wire.ActorSystem, Actor: "arbor-keeper", Via: "daemon",
		Summary: fmt.Sprintf("Arbor added 1 workspace (%d taken in)", took), Payload: payload,
	}
	k.o.Rows.AddFor(ctx, wire.DaemonSession{}, d)
}

// SetEnabled saves arbor.enabled and writes a settings.changed row on a change. Then it kicks the keeper.
func (k *Keeper) SetEnabled(ctx context.Context, v wire.ArborSettings) (wire.ArborState, error) {
	k.cfgMu.Lock()
	cfg, _, err := k.o.Paths.LoadConfig()
	if err != nil {
		k.cfgMu.Unlock()
		return k.State(), err
	}
	was := cfg.ArborOn(k.o.Override)
	if cfg.Arbor == nil {
		cfg.Arbor = &config.ArborConfig{}
	}
	cfg.Arbor.Enabled = &v.Enabled
	err = k.o.Paths.SaveConfig(cfg)
	k.cfgMu.Unlock()
	if err != nil {
		return k.State(), err
	}
	if was != v.Enabled && k.o.Rows != nil {
		now := k.now()
		via := v.Via
		if via == "" {
			via = "cli"
		}
		payload, _ := json.Marshal(map[string]any{"section": "arbor", "keys": []string{"enabled"}, "from": k.o.Machine})
		k.o.Rows.AddFor(ctx, wire.DaemonSession{}, wire.EventDraft{
			ID: fmt.Sprintf("arbor-setting:%s:%d", k.o.Machine, now.UnixMilli()), At: now,
			Kind: wire.KindSettingsChanged, Machine: k.o.Machine, ActorType: wire.ActorHuman, Via: via,
			Summary: "Arbor settings changed from " + k.o.Machine, Payload: payload,
		})
	}
	k.mu.Lock()
	k.state.Enabled = v.Enabled
	s := cloneState(k.state)
	k.mu.Unlock()
	k.Kick()
	return s, nil
}

// Routes gives GET /v1/arbor (member), PUT /v1/arbor/settings and POST /v1/arbor/sync (loopback only).
func (k *Keeper) Routes() []server.Route {
	return []server.Route{
		{Pattern: "GET /v1/arbor", Access: server.Member, Handle: func(w http.ResponseWriter, _ *http.Request) {
			server.WriteJSON(w, http.StatusOK, k.State())
		}},
		{Pattern: "PUT /v1/arbor/settings", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var v wire.ArborSettings
			if !server.Decode(w, r, maxSettingsBody, "", &v) {
				return
			}
			s, err := k.SetEnabled(r.Context(), v)
			if err != nil {
				server.WriteError(w, http.StatusInternalServerError, err.Error())
				return
			}
			server.WriteJSON(w, http.StatusOK, s)
		}},
		{Pattern: "POST /v1/arbor/sync", Access: server.LoopbackOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			s, err := k.Sync(r.Context())
			if err != nil {
				server.WriteError(w, http.StatusBadGateway, err.Error())
				return
			}
			server.WriteJSON(w, http.StatusOK, s)
		}},
	}
}
