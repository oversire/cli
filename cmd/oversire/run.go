package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/adapter/hub"
	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/code/wtgroup"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/orders"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/session/runtime"
)

const (
	// stopWait is the wait after a refused token or hello, so that the service does not retry fast.
	stopWait = time.Hour
	// tasksStop is the longest wait for the tasks before the data files close.
	tasksStop = 10 * time.Second
)

// registry has ov when it is not nil, and orca when its CLI is on this machine. local gives the
// visor to the orca driver; nil keeps the driver on the Orca CLI only. The registry makes the worktree
// groups, and the orca driver keeps the book of the tabs of the main workspaces.
func (c *cli) registry(ov runtime.Runtime, local *localSessions) *runtime.Registry {
	var rts []runtime.Runtime
	if ov != nil {
		rts = append(rts, ov)
	}
	if exe, ok := c.findOrca(); ok {
		o := orca.New(exe, c.cmds).WithLog(c.log).WithTabs(orca.NewTabBook(filepath.Join(c.paths.Dir, "orca-tabs.json"))).WithStartScripts(filepath.Join(c.paths.Dir, "orca-launch"))
		if local != nil {
			local.useOrca(o)
		}
		rts = append(rts, o)
	}
	return runtime.NewRegistry(rts...).WithGroups(wtgroup.New(proc.Local{}))
}

// errRestart ends run after an update, so that its deferred closes run before the new binary replaces it.
var errRestart = errors.New("daemon: restart with the new binary")

// errMoved ends run after an update that put the new binary in another folder. c.moved tells where.
var errMoved = errors.New("daemon: restart from the new folder")

func (c *cli) run(ctx context.Context) error {
	ctx = obs.WithTrace(ctx, "") // the daemon is no one command: each unit of its work has its own trace
	// Before the first child of this image: the children that are here now come from the image before an in-place restart.
	inherited, err := proc.Children(os.Getpid())
	if err != nil {
		c.log.Warn("list the inherited children", "err", err)
	} else if len(inherited) > 0 {
		c.log.Info("inherited children", "count", len(inherited))
	}
	reaper := proc.NewReaper(inherited, c.log)
	go reaper.Run(ctx)
	if goruntime.GOOS == "darwin" || goruntime.GOOS == "linux" {
		if p := proc.LoginPath(ctx, os.Getenv("SHELL")); p != "" {
			os.Setenv("PATH", proc.MergePath(p, os.Getenv("PATH")))
		} else {
			c.log.Warn("no PATH from the login shell; tools out of the PATH of the service are not found")
		}
	}
	cfg, err := c.setup(ctx)
	if err != nil {
		return err
	}
	// The caffeinate of the image before a restart still watches this pid.
	if cfg.KeepAwake && goruntime.GOOS == "darwin" && !reaper.Has("caffeinate") {
		cmd := exec.Command("/usr/bin/caffeinate", "-s", "-w", strconv.Itoa(os.Getpid()))
		if err := cmd.Start(); err != nil {
			c.log.Warn("caffeinate failed", "err", err)
		} else {
			go func() { _ = cmd.Wait() }()
		}
	}
	data, err := cfg.Data()
	if err != nil {
		return err
	}
	if c.reloadServiceIfOld(ctx, data) {
		// launchd stops this process soon. A start now would lose its first rows, such as daemon.updated.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(reloadWait):
			c.log.Warn("service reload did not stop the daemon; it starts", "wait", reloadWait)
		}
	}
	// agents lists the models of each harness. The sessions run in the visor. The ledger stops the
	// agent processes that a daemon from before the visor left behind.
	agents := agentwire.New(agentwire.Options{ClientName: "oversire", ClientVersion: version, LedgerPath: filepath.Join(data, "agents.json"), Logger: c.log})
	_ = agents.Reconcile()
	// The first defer runs last: the tasks and the sessions write to the data files.
	defer func() {
		if c.atExit != nil {
			c.atExit()
		}
	}()
	var client *hub.Client
	reps := &reports{}
	local, err := c.openSessions(ctx, cfg, data, reps)
	if err != nil {
		return err
	}
	defer func() {
		ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		local.Close(ctx)
		agents.Close(ctx)
	}()
	reg := c.registry(local.Runtime(), local)
	c.log.Info("daemon start", "version", version, "roles", cfg.Roles, "hub", cfg.Hub, "device", cfg.Device, "runtimes", reg.IDs(), "data", data)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates := fleet.NewLoop(c.newUpdater(), version, time.Now)
	updates.Log = c.log

	var tasks []func(context.Context) error
	// One allow list, journal and order runner for the hub path and the direct path.
	allowList := orders.AllowFile{Path: c.paths.Allow()}
	journal := hub.OpenJournal(c.paths.Journal())
	runner := orders.NewRunner(orderRuntimes{reg}, allowList, journal, time.Now)
	// The hub token serves the runner and the cloud alert reports.
	var token string
	if cfg.Paired() {
		if token, err = c.secrets.Get(ctx, cfg.Device); err != nil {
			if cfg.Has(config.RoleRunner) {
				return &exitError{2, err}
			}
			c.log.Warn("alerts: no hub token", "err", err)
		}
	}
	if cfg.Has(config.RoleRunner) && cfg.Paired() {
		state := config.NewStateFile(c.paths.State(), config.State{Device: cfg.Device, Hub: cfg.Hub, Version: version})
		client = hub.NewClient(cfg.Hub, token, version, orderRuntimes{reg}, allowList, journal, state)
		client.Log = c.log
		runner = client.Runner()
		reps.add(client)
		client.OnUpdate = func(string) { updates.Hint() }
		tasks = append(tasks, c.hubTask(client))
	}
	if cfg.Has(config.RoleServe) {
		hubHealth := func() string {
			if client == nil {
				return "off"
			}
			return "on"
		}
		serve, err := c.serveTasks(ctx, cfg, token, reg, data, hubHealth, runner, reps, updates, agents, agents, local)
		if err != nil {
			return err
		}
		tasks = append(tasks, serve...)
		defer c.atStop()
	}
	// After the serve block: it sets the event sink of the loop.
	go updates.Run(ctx)
	// Boot after the sinks are in, so that each sink gets the sessions that run already.
	if err := local.Boot(ctx, reps); err != nil {
		return err
	}
	tasks = append(tasks, local.Serve)
	if c.env("XPC_SERVICE_NAME") == service.Current().Label && config.Home() == "" {
		tasks = append(tasks, service.NewLogRotator(c.service.LogPath(), c.log).Run)
	}

	done := make(chan error, len(tasks))
	for _, t := range tasks {
		go func() { done <- t(ctx) }()
	}
	select {
	case r := <-updates.Installed():
		c.log.Info("daemon updated, restart", "version", r.Installed, "exe", r.Exe)
		cancel()
		for range tasks {
			<-done
		}
		if r.Exe != "" {
			c.moved = r
			return errMoved
		}
		return errRestart
	case err = <-done:
		cancel()
		late := time.After(tasksStop)
		for left := len(tasks) - 1; left > 0; left-- {
			select {
			case <-done:
			case <-late:
				c.log.Warn("stop: tasks still run", "tasks", left)
				left = 0
			}
		}
	}
	cancel()
	if ctx.Err() != nil && err == nil {
		return nil
	}
	return err
}

// reloadWait is the longest wait for launchd to stop the daemon after a reload starts.
const reloadWait = 30 * time.Second

// reloadServiceIfOld fixes the plist of an old install, one time for each template. The daemon keeps its
// job until launchd boots it out, so the job of an old install keeps the old process type.
// It tells if it started the reload job.
func (c *cli) reloadServiceIfOld(ctx context.Context, data string) bool {
	if c.env("XPC_SERVICE_NAME") != service.Current().Label || config.Home() != "" || !c.service.Outdated() {
		return false
	}
	marker := filepath.Join(data, "service-reload")
	hash := c.service.TemplateHash()
	if b, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(b)) == hash {
		return false
	}
	if err := config.WriteFile(marker, []byte(hash+"\n"), 0o600); err != nil {
		c.log.Warn("service reload marker not written", "err", err)
		return false
	}
	c.log.Info("service file is old, reload")
	if err := c.service.Reload(ctx); err != nil {
		c.log.Warn("service reload failed", "err", err)
		return false
	}
	return true
}

// reloadService runs in the one-shot launchd job. It writes the plist again with the current exe, and
// leaves config.json as it is, so that a keep-awake setting stays.
func (c *cli) reloadService(ctx context.Context) error {
	err := c.service.Install(ctx)
	if rerr := c.service.RemoveReload(); err == nil {
		err = rerr
	}
	return err
}

// hubTask runs the hub client. After a refused token or hello, it waits, so that the service does not retry fast.
func (c *cli) hubTask(client *hub.Client) func(context.Context) error {
	return func(ctx context.Context) error {
		err := client.Run(ctx)
		if ctx.Err() != nil {
			return nil
		}
		var refused *hub.RefusedError
		if errors.Is(err, hub.ErrUnauthorized) || errors.As(err, &refused) {
			c.log.Error("hub stop", "err", err, "wait", stopWait)
			select {
			case <-ctx.Done():
			case <-time.After(stopWait):
			}
		}
		return err
	}
}

// orderRuntimes gives the work orders of the hub and of the apps to the runtimes.
type orderRuntimes struct{ *runtime.Registry }

func (o orderRuntimes) Do(ctx context.Context, w orders.WorkOrder) (*session.WorkOrderResult, error) {
	return o.Registry.Do(ctx, w.Runtime, runtime.Order{ID: w.ID, ExpiresAt: w.ExpiresAt}, w.Payload)
}

// reports passes the session reports of the oversire runtime to the sinks that the daemon makes after the runtime:
// the hub client, the session book and the direct orders. Without a sink, it drops them.
type reports struct {
	mu    sync.Mutex
	sinks []reporter
}

// reporter gets the session reports of the oversire runtime. A pathsReporter also gets the changed paths.
type reporter interface{ Report(s session.RunnerSession) }

type pathsReporter interface {
	ReportPaths(order string, p session.ChangedPaths)
}

func (r *reports) add(s reporter) {
	r.mu.Lock()
	r.sinks = append(r.sinks, s)
	r.mu.Unlock()
}

func (r *reports) all() []reporter {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sinks)
}

func (r *reports) Report(s session.RunnerSession) {
	for _, sink := range r.all() {
		sink.Report(s)
	}
}

// staleEnder is a sink that keeps sessions of the runtime from before a restart.
type staleEnder interface {
	EndRunnerSessions(known func(id string) bool)
}

// booted ends the kept sessions that the runtime does not know after its boot.
func (r *reports) booted(known func(id string) bool) {
	for _, sink := range r.all() {
		if e, ok := sink.(staleEnder); ok {
			e.EndRunnerSessions(known)
		}
	}
}

func (r *reports) ReportPaths(order string, p session.ChangedPaths) {
	for _, sink := range r.all() {
		if pr, ok := sink.(pathsReporter); ok {
			pr.ReportPaths(order, p)
		}
	}
}
