package main

import (
	"context"
	"errors"
	"log/slog"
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
	"github.com/oversire/cli/internal/cli"
	"github.com/oversire/cli/internal/cli/selfupdate"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/code/wtgroup"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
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

// daemon is the wiring of the serve and the run roles.
type daemon struct {
	paths      config.Paths
	log        *slog.Logger
	logBook    *obs.Book // the handler of log; nil in a test
	cmds       *proc.Logged
	secrets    *secret.Store
	service    *service.Manager
	exe        string
	home       string
	findOrca   func() (string, bool) // finds the Orca CLI of this machine
	env        func(key string) string
	setup      func(context.Context) (config.Config, error) // loads the config
	newUpdater func() *selfupdate.Updater

	stop context.CancelCauseFunc // cancels the context of all tasks; run sets it

	// The command reads these after run.
	moved  fleet.Result // the move that ended run, with cli.ErrMoved
	atStop func()       // waits for work that must not stop in the middle; serveTasks sets it
	atExit func()       // closes core.db and telemetry.db; serveTasks sets it
}

// newDaemon makes the daemon from the values of the program.
func newDaemon(d cli.DaemonDeps) *daemon {
	return &daemon{paths: d.Paths, log: d.Log, logBook: d.LogBook, cmds: d.Cmds, secrets: d.Secrets, service: d.Service,
		exe: d.Exe, home: d.Home, findOrca: d.FindOrca, env: d.Env, setup: d.Setup, newUpdater: d.NewUpdater}
}

// newRegistry has ov when it is not nil, and orca when its CLI is on this machine. local gives the
// visor to the orca driver; nil keeps the driver on the Orca CLI only. The registry makes the worktree
// groups, and the orca driver keeps the book of the tabs of the main workspaces.
func newRegistry(ov runtime.Runtime, local *localSessions, findOrca func() (string, bool), cmds *proc.Logged,
	log *slog.Logger, dir string) *runtime.Registry {
	var rts []runtime.Runtime
	if ov != nil {
		rts = append(rts, ov)
	}
	if exe, ok := findOrca(); ok {
		o := orca.New(exe, cmds).WithLog(log).WithTabs(orca.NewTabBook(filepath.Join(dir, "orca-tabs.json"))).WithStartScripts(filepath.Join(dir, "orca-launch"))
		if local != nil {
			local.useOrca(o)
		}
		rts = append(rts, o)
	}
	return runtime.NewRegistry(rts...).WithGroups(wtgroup.New(proc.Local{}))
}

func (dm *daemon) run(ctx context.Context) error {
	ctx = obs.WithTrace(ctx, "") // the daemon is no one command: each unit of its work has its own trace
	// Before the first child of this image: the children that are here now come from the image before an in-place restart.
	inherited, err := proc.Children(os.Getpid())
	if err != nil {
		dm.log.Warn("list the inherited children", "err", err)
	} else if len(inherited) > 0 {
		dm.log.Info("inherited children", "count", len(inherited))
	}
	reaper := proc.NewReaper(inherited, dm.log)
	go reaper.Run(ctx)
	if goruntime.GOOS == "darwin" || goruntime.GOOS == "linux" {
		if p := proc.LoginPath(ctx, os.Getenv("SHELL")); p != "" {
			os.Setenv("PATH", proc.MergePath(p, os.Getenv("PATH")))
		} else {
			dm.log.Warn("no PATH from the login shell; tools out of the PATH of the service are not found")
		}
	}
	cfg, err := dm.setup(ctx)
	if err != nil {
		return err
	}
	// The caffeinate of the image before a restart still watches this pid.
	if cfg.KeepAwake && goruntime.GOOS == "darwin" && !reaper.Has("caffeinate") {
		cmd := exec.Command("/usr/bin/caffeinate", "-s", "-w", strconv.Itoa(os.Getpid()))
		if err := cmd.Start(); err != nil {
			dm.log.Warn("caffeinate failed", "err", err)
		} else {
			go func() { _ = cmd.Wait() }()
		}
	}
	data, err := cfg.Data()
	if err != nil {
		return err
	}
	if dm.reloadServiceIfOld(ctx, data) {
		// launchd stops this process soon. A start now would lose its first rows, such as daemon.updated.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(reloadWait):
			dm.log.Warn("service reload did not stop the daemon; it starts", "wait", reloadWait)
		}
	}
	// agents lists the models of each harness. The sessions run in the visor. The ledger stops the
	// agent processes that a daemon from before the visor left behind.
	agents := agentwire.New(agentwire.Options{ClientName: "oversire", ClientVersion: version, LedgerPath: filepath.Join(data, "agents.json"), Logger: dm.log})
	_ = agents.Reconcile()
	// The first defer runs last: the tasks and the sessions write to the data files.
	defer func() {
		if dm.atExit != nil {
			dm.atExit()
		}
	}()
	var client *hub.Client
	reps := &reports{}
	local, err := dm.openSessions(ctx, cfg, data, reps)
	if err != nil {
		return err
	}
	defer func() {
		ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		local.Close(ctx)
		agents.Close(ctx)
	}()
	reg := newRegistry(local.Runtime(), local, dm.findOrca, dm.cmds, dm.log, dm.paths.Dir)
	dm.log.Info("daemon start", "version", version, "roles", cfg.Roles, "hub", cfg.Hub, "device", cfg.Device, "runtimes", reg.IDs(), "data", data)

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	dm.stop = cancel
	updates := fleet.NewLoop(dm.newUpdater(), version, time.Now)
	updates.Log = dm.log

	var tasks []func(context.Context) error
	// One allow list, journal and order runner for the hub path and the direct path.
	allowList := orders.AllowFile{Path: dm.paths.Allow()}
	journal := hub.OpenJournal(dm.paths.Journal())
	runner := orders.NewRunner(orderRuntimes{reg}, allowList, journal, time.Now)
	// The hub token serves the runner and the cloud alert reports.
	var token string
	if cfg.Paired() {
		if token, err = dm.secrets.Get(ctx, cfg.Device); err != nil {
			if cfg.Has(config.RoleRunner) {
				return &cli.ExitError{Code: 2, Err: err}
			}
			dm.log.Warn("alerts: no hub token", "err", err)
		}
	}
	if cfg.Has(config.RoleRunner) && cfg.Paired() {
		state := config.NewStateFile(dm.paths.State(), config.State{Device: cfg.Device, Hub: cfg.Hub, Version: version})
		client = hub.NewClient(cfg.Hub, token, version, orderRuntimes{reg}, allowList, journal, state)
		client.Log = dm.log
		runner = client.Runner()
		reps.add(client)
		client.OnUpdate = func(string) { updates.Hint() }
		tasks = append(tasks, dm.hubTask(client))
	}
	if cfg.Has(config.RoleServe) {
		hubHealth := func() string {
			if client == nil {
				return "off"
			}
			return "on"
		}
		serve, err := dm.serveTasks(ctx, cfg, token, reg, data, hubHealth, runner, reps, updates, agents, agents, local)
		if err != nil {
			return err
		}
		tasks = append(tasks, serve)
		defer dm.atStop()
	}
	// After the serve block: it sets the event sink of the loop.
	go updates.Run(ctx)
	// Boot after the sinks are in, so that each sink gets the sessions that run already.
	if err := local.Boot(ctx, reps); err != nil {
		return err
	}
	tasks = append(tasks, local.Serve)
	if dm.env("XPC_SERVICE_NAME") == service.Current().Label && config.Home() == "" {
		tasks = append(tasks, service.NewLogRotator(dm.service.LogPath(), dm.log).Run)
	}

	done := make(chan error, len(tasks))
	for _, t := range tasks {
		go func() { done <- t(ctx) }()
	}
	select {
	case r := <-updates.Installed():
		dm.log.Info("daemon updated, restart", "version", r.Installed, "exe", r.Exe)
		cancel(nil)
		for range tasks {
			<-done
		}
		if r.Exe != "" {
			dm.moved = r
			return cli.ErrMoved
		}
		return cli.ErrRestart
	case err = <-done:
		cancel(nil)
		late := time.After(tasksStop)
		for left := len(tasks) - 1; left > 0; left-- {
			select {
			case <-done:
			case <-late:
				dm.log.Warn("stop: tasks still run", "tasks", left)
				left = 0
			}
		}
	}
	cancel(nil)
	// The error of a job of the serve role that ended is the error of the daemon.
	var ended taskEnded
	if errors.As(context.Cause(ctx), &ended) {
		return ended.err
	}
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
func (dm *daemon) reloadServiceIfOld(ctx context.Context, data string) bool {
	if dm.env("XPC_SERVICE_NAME") != service.Current().Label || config.Home() != "" || !dm.service.Outdated() {
		return false
	}
	marker := filepath.Join(data, "service-reload")
	hash := dm.service.TemplateHash()
	if b, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(b)) == hash {
		return false
	}
	if err := config.WriteFile(marker, []byte(hash+"\n"), 0o600); err != nil {
		dm.log.Warn("service reload marker not written", "err", err)
		return false
	}
	dm.log.Info("service file is old, reload")
	if err := dm.service.Reload(ctx); err != nil {
		dm.log.Warn("service reload failed", "err", err)
		return false
	}
	return true
}

// hubTask runs the hub client. After a refused token or hello, it waits, so that the service does not retry fast.
func (dm *daemon) hubTask(client *hub.Client) func(context.Context) error {
	return func(ctx context.Context) error {
		err := client.Run(ctx)
		if ctx.Err() != nil {
			return nil
		}
		var refused *hub.RefusedError
		if errors.Is(err, hub.ErrUnauthorized) || errors.As(err, &refused) {
			dm.log.Error("hub stop", "err", err, "wait", stopWait)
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
