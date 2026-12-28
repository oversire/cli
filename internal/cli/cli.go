// Package cli holds the commands of the OverSire CLI. cmd/oversire wires them with the daemon and the adapters.
package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/cli/hook"
	"github.com/oversire/cli/internal/cli/selfupdate"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/vendors"
)

// usageHead starts the usage text. Each family adds its own lines (see families).
const usageHead = `oversire is the OverSire CLI.

Usage:
`

// usageTail ends the usage text.
const usageTail = `  oversire help [COMMAND] [--json]                     show the help of a command and its arguments
  oversire version                                     show the version
`

// family is one group of commands. Each family has its own file, and families lists it.
type family struct {
	name  string // the first word of the commands
	order int    // the place of its usage lines in the usage text
	usage string // the usage lines, as in usageHead, with a new line at the end
	// run does the command. Nil: main() runs the command before dispatch (digest, ticket, visor).
	run func(c *CLI, ctx context.Context, args []string) error
	// local: the commands act on this machine, so they use the local daemon also in client mode.
	local bool
}

// families lists each family by order. A new family takes a free order.
func families() []family {
	return []family{
		{name: "daemon", order: 10, usage: daemonHelp, run: (*CLI).daemon, local: true},
		{name: "status", order: 15, run: (*CLI).status, local: true},
		{name: "hub", order: 20, usage: hubHelp, run: (*CLI).hub, local: true},
		{name: "hooks", order: 30, usage: hooksHelp, run: (*CLI).hooks, local: true},
		{name: "group", order: 40, usage: groupHelp, run: (*CLI).group},
		{name: "join", order: 50, usage: joinHelp, run: (*CLI).join, local: true},
		{name: "client", order: 55, usage: clientHelp, run: (*CLI).client, local: true},
		{name: "orca", order: 60, usage: orcaHelp, run: (*CLI).orca, local: true},
		{name: "digest", order: 70, usage: digestHelp},
		{name: "step", order: 80, usage: stepHelp, run: (*CLI).step},
		{name: "epic", order: 90, usage: epicHelp, run: (*CLI).epic},
		{name: "project", order: 100, usage: projectHelp, run: (*CLI).project},
		{name: "item", order: 110, usage: itemHelp, run: (*CLI).item},
		{name: "needs", order: 115, usage: needsHelp, run: (*CLI).needs},
		{name: "notice", order: 116, usage: noticeHelp, run: (*CLI).notice},
		{name: "light", order: 117, usage: lightHelp, run: (*CLI).light},
		{name: "popover", order: 118, usage: popoverHelp, run: (*CLI).popover},
		{name: "intake", order: 120, usage: intakeHelp, run: (*CLI).intake},
		{name: "people", order: 130, usage: peopleHelp, run: (*CLI).people},
		{name: "activity", order: 140, usage: activityHelp, run: (*CLI).activity},
		{name: "app", order: 150, usage: appHelp, run: (*CLI).app},
		{name: "vendor", order: 160, usage: vendorHelp, run: (*CLI).vendor},
		{name: "review", order: 170, usage: reviewHelp + reviewHumanHelp, run: (*CLI).review},
		{name: "open", order: 180, usage: openHelp, run: (*CLI).open},
		{name: "open-in", order: 181, usage: openInHelp, run: (*CLI).openIn},
		{name: "worker", order: 190, usage: workerHelp, run: (*CLI).worker},
		{name: "visor", order: 200, usage: visorHelp},
		{name: "ticket", order: 210, usage: ticketHelp},
		{name: "ci", order: 220, usage: ciHelp, run: (*CLI).ci},
		{name: "verify", order: 230, usage: verifyHelp, run: (*CLI).verify},
		{name: "testmap", order: 240, usage: testmapHelp, run: (*CLI).testmap},
		{name: "session", order: 300, usage: sessionHelp, run: (*CLI).session},
		{name: "question", order: 305, usage: questionHelp, run: (*CLI).question},
		{name: "runbook", order: 310, usage: runbookHelp, run: (*CLI).runbook},
		{name: "conduct", order: 312, usage: conductHelp, run: (*CLI).conduct},
		{name: "events", order: 315, usage: eventsHelp, run: (*CLI).events},
		{name: "runtime", order: 320, usage: runtimeHelp, run: (*CLI).runtime},
		{name: "workspace", order: 325, usage: workspaceHelp, run: (*CLI).workspace},
		{name: "worktree", order: 330, usage: worktreeHelp, run: (*CLI).worktree},
		{name: "agent", order: 334, usage: agentCmds().usage(), run: (*CLI).agent},
		{name: "secrets", order: 335, run: (*CLI).secretsOld},
		{name: "queue", order: 340, usage: queueHelp, run: (*CLI).queue},
		{name: "autopilot", order: 342, usage: autopilotHelp, run: (*CLI).autopilot},
		{name: "plan", order: 345, usage: planHelp, run: (*CLI).plan},
		{name: "pr", order: 350, usage: prHelp, run: (*CLI).pr},
		{name: "machine", order: 355, usage: machineHelp, run: (*CLI).machineCmd},
		{name: "insights", order: 360, usage: insightsHelp, run: (*CLI).insights},
		{name: "cloud", order: 365, usage: cloudHelp, run: (*CLI).cloud},
		{name: "alerts", order: 366, usage: alertsHelp, run: (*CLI).alerts},
		{name: "limits", order: 367, run: (*CLI).limitsOld},
		{name: "approvals", order: 368, usage: approvalsHelp, run: (*CLI).approvals},
		{name: "accounts", order: 369, usage: accountsHelp, run: (*CLI).accounts},
		{name: "groom", order: 370, usage: groomHelp, run: (*CLI).groom},
		{name: "area", order: 371, usage: areaHelp, run: (*CLI).area},
		{name: "pace", order: 372, usage: paceHelp, run: (*CLI).pace},
		{name: "data", order: 374, usage: dataHelp, run: (*CLI).data},
		{name: "artifact", order: 375, usage: artifactHelp, run: (*CLI).artifact},
		{name: "arbor", order: 376, usage: arborHelp, run: (*CLI).arbor, local: true},
		{name: "ai", order: 378, usage: aiHelp, run: (*CLI).ai},
		{name: "settings", order: 380, usage: settingsUsage, run: (*CLI).settingsCommand},
		{name: "repo", order: 382, usage: repoUsage, run: (*CLI).repo},
		{name: "web", order: 384, usage: webHelp, run: (*CLI).web},
		{name: "logs", order: 385, usage: logsHelp, run: (*CLI).logs, local: true},
		{name: "problems", order: 386, usage: problemsHelp, run: (*CLI).problems},
		{name: "snap", order: 387, usage: snapHelp, run: (*CLI).snap},
		{name: "why", order: 388, usage: whyHelp, run: (*CLI).why, local: true},
		{name: "backup", order: 389, usage: backupUsage, run: (*CLI).backup},
		{name: "update", order: 900, usage: updateHelp, run: func(c *CLI, ctx context.Context, _ []string) error { return c.update(ctx) }, local: true},
	}
}

// familyNamed gives the family that owns a command word.
func familyNamed(name string) (family, bool) {
	list := families()
	if i := slices.IndexFunc(list, func(f family) bool { return f.name == name }); i >= 0 {
		return list[i], true
	}
	return family{}, false
}

// UsageText is the usage head, the usage of each family by order, and the usage tail.
func UsageText() string {
	list := families()
	slices.SortFunc(list, func(a, b family) int { return cmp.Compare(a.order, b.order) })
	var b strings.Builder
	b.WriteString(usageHead)
	for _, f := range list {
		b.WriteString(f.usage)
	}
	b.WriteString(usageTail)
	return b.String()
}

// unknownCommand is the error for a word that no family owns.
func unknownCommand(cmd string) error {
	return &ExitError{2, fmt.Errorf("unknown command %q\n\n%s", cmd, UsageText())}
}

// renamed maps the commands of oversire-runner to the new commands.
var renamed = map[string]string{ //nolint:gochecknoglobals // a constant table
	"run":       "oversire daemon run",
	"install":   "oversire daemon install",
	"uninstall": "oversire daemon uninstall",
	"pair":      "oversire hub pair",
}

// ExitError ends the program with a code.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }

// Unwrap gives the error of the command.
func (e *ExitError) Unwrap() error { return e.Err }

// ErrSilent ends the program without a message. The command printed its own.
var ErrSilent = errors.New("")

// waits are the poll times of the commands. newCLI sets defaultWaits, and a test makes them short.
type waits struct {
	floor            time.Duration // the least time between two wait calls that answer none
	ciStale          time.Duration // how long ci wait accepts stale answers before it exits with 3
	prSettle         time.Duration // how long review merge waits for the first CI run of a PR
	clientPoll       time.Duration // between two reads of a pair request
	clientPollMax    time.Duration // the longest wait for the approval of a pair request
	verifySubmit     time.Duration // the wait for the POST of a run: the daemon makes the key and the test map first
	autopilotPoll    time.Duration // between two reads while autopilot waits for a yes
	autopilotAskWait time.Duration // the longest wait for that yes
}

func defaultWaits() waits {
	return waits{floor: time.Second, ciStale: 2 * time.Minute, prSettle: time.Minute, clientPoll: time.Second,
		clientPollMax: 5 * time.Minute, verifySubmit: 2 * time.Minute, autopilotPoll: 2 * time.Second,
		autopilotAskWait: 10 * time.Minute}
}

// CLI is the program with the values of this run. New makes one.
type CLI struct {
	version string
	paths   config.Paths
	in      io.Reader
	out     io.Writer
	errOut  io.Writer // nil is os.Stderr
	log     *slog.Logger
	logBook *obs.Book // the handler of log; nil in a test
	level   *slog.LevelVar
	cmds    *proc.Logged // the runner of the daemon commands; it writes a line for each one
	secrets *secret.Store
	// clientStore keeps the credential of client mode; nil makes the real one (see clientSecrets).
	clientStore *secret.Store
	// local: the command uses the local daemon also when this CLI is paired as a client.
	local   bool
	service *service.Manager
	migrate func(context.Context) ([]string, error) // see Options.Migrate
	exe     string
	home    string
	wd      string                                                                // the working folder of the review command; empty is the folder of the process
	git     func(ctx context.Context, dir string, args ...string) (string, error) // runs git; nil is the real git
	tty     func(io.Writer) bool                                                  // tells if out is a terminal; nil checks the file
	getenv  func(string) string                                                   // reads the env; nil is os.Getenv
	restart func(exe string) error                                                // starts the new binary
	updater func(exe string) *selfupdate.Updater                                  // makes the updater; nil is the real one
	clock   func() time.Time                                                      // the clock of the CI printer; nil is time.Now
	zone    *time.Location                                                        // the zone of printed clock times; nil is time.Local
	browse  func(url string) error                                                // opens a web page; nil runs open (macOS) or xdg-open (Linux)
	apps    []string                                                              // the places of OverSire.app; nil is the Applications folders
	bundle  bundleRunner                                                          // runs the binary of the app; nil is proc.Local

	waits    waits
	findOrca func() (string, bool) // finds the Orca CLI of this machine
	// The calls of the pair commands.
	newPeer func(*http.Client) fleet.Remote // calls a daemon of a group
	hubPair func(ctx context.Context, hubURL, code, name string) (vendors.PairResult, error)
	// The parts of the program that need the daemon or an adapter.
	runtimeIDs func() []string
	runDaemon  func(context.Context, DaemonDeps) (fleet.Result, error)
	visorHook  func(getenv func(string) string, home string) hook.Forwarder
	restore    func(ctx context.Context, data, machine, name string, book func() settings.Settings) (backup.Report, error)
}

// Options are the values and the seams that cmd/oversire gives to New.
type Options struct {
	Version     string
	Paths       config.Paths
	In          io.Reader
	Out         io.Writer
	ErrOut      io.Writer // nil is os.Stderr
	Log         *slog.Logger
	LogBook     *obs.Book
	Level       *slog.LevelVar
	Cmds        *proc.Logged
	Secrets     *secret.Store
	ClientStore *secret.Store // nil makes the real store of client mode
	Service     *service.Manager
	Exe         string
	Home        string
	Getenv      func(string) string // nil is os.Getenv
	Restart     func(exe string) error
	// Migrate moves an old install before the config loads. It gives the notes for the log. Nil: nothing moves.
	Migrate  func(context.Context) ([]string, error)
	FindOrca func() (string, bool)
	NewPeer  func(*http.Client) fleet.Remote
	HubPair  func(ctx context.Context, hubURL, code, name string) (vendors.PairResult, error)
	// RuntimeIDs gives the ids of the runtimes of this machine.
	RuntimeIDs func() []string
	// RunDaemon runs the daemon. With ErrMoved, the result tells where the new binary is.
	RunDaemon func(context.Context, DaemonDeps) (fleet.Result, error)
	// VisorHook gives the forward of a hook call to the visor. Nil: no forward.
	VisorHook func(getenv func(string) string, home string) hook.Forwarder
	// Restore puts a backup into the data folder.
	Restore func(ctx context.Context, data, machine, name string, book func() settings.Settings) (backup.Report, error)
}

// New makes the program.
func New(o Options) *CLI {
	return &CLI{version: o.Version, paths: o.Paths, in: o.In, out: o.Out, errOut: o.ErrOut, log: o.Log, logBook: o.LogBook, level: o.Level,
		cmds: o.Cmds, secrets: o.Secrets, clientStore: o.ClientStore, service: o.Service, exe: o.Exe, home: o.Home,
		getenv: o.Getenv, restart: o.Restart, migrate: o.Migrate, findOrca: o.FindOrca, newPeer: o.NewPeer,
		hubPair: o.HubPair, runtimeIDs: o.RuntimeIDs, runDaemon: o.RunDaemon, visorHook: o.VisorHook, restore: o.Restore,
		waits: defaultWaits()}
}

// NewDigestCLI is the CLI of `oversire digest`. It makes no config folder: digest runs also on a host with no daemon.
func NewDigestCLI() *CLI {
	home, _ := os.UserHomeDir()
	return &CLI{out: os.Stdout, home: home, local: true}
}

// DaemonDeps are the values that the daemon takes from the program.
type DaemonDeps struct {
	Paths      config.Paths
	Log        *slog.Logger
	LogBook    *obs.Book // the handler of Log; nil in a test
	Cmds       *proc.Logged
	Secrets    *secret.Store
	Service    *service.Manager
	Exe        string
	Home       string
	FindOrca   func() (string, bool) // finds the Orca CLI of this machine
	Env        func(key string) string
	Setup      func(context.Context) (config.Config, error) // loads the config
	NewUpdater func() *selfupdate.Updater
}

// DaemonDeps gives the values for the daemon.
func (c *CLI) DaemonDeps() DaemonDeps {
	return DaemonDeps{Paths: c.paths, Log: c.log, LogBook: c.logBook, Cmds: c.cmds, Secrets: c.secrets, Service: c.service,
		Exe: c.exe, Home: c.home, FindOrca: c.findOrca, Env: c.env, Setup: c.setup, NewUpdater: c.newUpdater}
}

// ErrRestart ends the daemon after an update, so that its deferred closes run before the new binary replaces it.
var ErrRestart = errors.New("daemon: restart with the new binary")

// ErrMoved ends the daemon after an update that put the new binary in another folder.
var ErrMoved = errors.New("daemon: restart from the new folder")

// newUpdater makes the updater of this binary. On a Mac, it moves to ~/.local/bin when the folder is not writable.
// A test daemon with a home override never moves.
func (c *CLI) newUpdater() *selfupdate.Updater {
	if c.updater != nil {
		return c.updater(c.exe)
	}
	u := selfupdate.NewUpdater(&http.Client{Timeout: 5 * time.Minute}, proc.Local{}, selfupdate.LatestURL, c.version, goruntime.GOOS, goruntime.GOARCH, c.exe)
	if goruntime.GOOS == "darwin" && config.Home() == "" {
		u = u.WithUserBin(filepath.Join(c.home, ".local", "bin"))
	}
	return u
}

func (c *CLI) restartTo(exe string) error { return c.restart(exe) }

func (c *CLI) env(key string) string {
	if c.getenv != nil {
		return c.getenv(key)
	}
	return os.Getenv(key)
}

// harnessSession is the agent session that runs this process, as its harness names it. The zero value is a human.
type harnessSession struct {
	harness string
	id      string
}

// harnessSessionOf reads the agent session from the env. Claude comes first: a nested agent can inherit its env.
// The order is Claude, Codex, OpenCode, omp.
func harnessSessionOf(getenv func(string) string) harnessSession {
	for _, p := range []struct{ harness, key string }{
		{hooks.Claude{}.Name(), "CLAUDE_CODE_SESSION_ID"},
		{hooks.Codex{}.Name(), "CODEX_THREAD_ID"},
	} {
		if id := getenv(p.key); id != "" {
			return harnessSession{harness: p.harness, id: id}
		}
	}
	if id := getenv("OPENCODE_SESSION_ID"); id != "" {
		// The OpenCode plugin gives the harness name with the same rule.
		harness := hooks.OpenCode{}.Name()
		if getenv("ORCA_OPENCODE_AGENT") == "opencode2" {
			harness = hooks.OpenCode{Agent: "opencode2"}.Name()
		}
		return harnessSession{harness: harness, id: id}
	}
	if id := getenv("PI_SESSION_ID"); id != "" {
		return harnessSession{harness: "omp", id: id}
	}
	if raw := getenv("OMP_BASH_SESSION"); raw != "" {
		if id, _, _ := strings.Cut(raw, "@"); id != "" {
			return harnessSession{harness: "omp", id: id}
		}
	}
	return harnessSession{}
}

func (c *CLI) agentSession() harnessSession {
	return harnessSessionOf(c.env)
}

// orcaEnv gives the env value of key, or "" in an OpenCode shell. An OpenCode shell runs in the shared OpenCode
// service, so its Orca values name the pane that started the service, not this session.
func (c *CLI) orcaEnv(key string) string {
	if h := c.agentSession().harness; h == (hooks.OpenCode{}).Name() || h == (hooks.OpenCode{Agent: "opencode2"}).Name() {
		return ""
	}
	return c.env(key)
}

func (c *CLI) stderr() io.Writer {
	if c.errOut == nil {
		return os.Stderr
	}
	return c.errOut
}

// Dispatch runs the command of args.
func (c *CLI) Dispatch(ctx context.Context, args []string) error {
	cmd, rest := args[0], args[1:]
	ctx = obs.WithTrace(ctx, obs.EnvironTrace())
	if f, ok := familyNamed(cmd); ok && f.run != nil {
		c.local = c.local || f.local
		return f.run(c, ctx, rest)
	}
	switch {
	case cmd == "version" || cmd == "--version" || cmd == "-v":
		fmt.Fprintln(c.out, c.version)
		return nil
	case cmd == "help" || cmd == "--help" || cmd == "-h":
		return c.help(ctx, rest)
	case renamed[cmd] != "":
		return &ExitError{2, fmt.Errorf("%q is now %q.", cmd, renamed[cmd])}
	}
	return unknownCommand(cmd)
}

// setup migrates an oversire-runner install, then loads the config. A new install gets the role serve.
func (c *CLI) setup(ctx context.Context) (config.Config, error) {
	if c.migrate != nil {
		notes, err := c.migrate(ctx)
		if err != nil {
			return config.Config{}, err
		}
		for _, n := range notes {
			c.log.Warn(n) //nolint:sloglint // the line of a command has no trace
		}
	}
	cfg, ok, err := c.paths.LoadConfig()
	if err != nil {
		return cfg, err
	}
	if !ok {
		cfg.Roles = []string{config.RoleServe}
		if err := c.paths.SaveConfig(cfg); err != nil {
			return cfg, err
		}
	}
	// A fixed name: the host name of a Mac changes with the network, and a new name starts a new group (OVERSIRE-413).
	if cfg.Name == "" {
		cfg.Name = fleet.SelfName(filepath.Join(c.paths.Dir, "group.json"))
		if cfg.Name == "" {
			cfg.Name = config.ShortHost()
		}
		if err := c.paths.SaveConfig(cfg); err != nil {
			return cfg, err
		}
		c.log.Info("machine name set", "name", cfg.Name) //nolint:sloglint // the line of a command has no trace
	}
	if c.level != nil {
		l, err := cfg.LogLevel(os.Getenv("OVERSIRE_LOG_LEVEL"))
		if err != nil {
			c.log.Warn("log level", "err", err) //nolint:sloglint // the line of a command has no trace
		}
		c.level.Set(l)
	}
	return cfg, nil
}
