// Command oversire is the OverSire CLI. Its daemon serves the live state of this machine to OverSire clients,
// and does work orders from the hub.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"

	goruntime "runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/oversire/cli/internal/adapter/orca"
	"github.com/oversire/cli/internal/cli/selfupdate"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/secret"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session/hooks"
	"github.com/oversire/cli/migrate"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// usageHead starts the usage text. Each family adds its own lines (see family).
const usageHead = `oversire is the OverSire CLI.

Usage:
`

// usageTail ends the usage text.
const usageTail = `  oversire help [COMMAND] [--json]                     show the help of a command and its arguments
  oversire version                                     show the version
`

// family is one group of commands. Each family has its own file, and it calls addFamily in init().
// A new family needs no change in main.go. The orders of the families that exist: daemon 10 to testmap 240, update 900.
// New families (OVERSIRE-652) take the reserved orders: session 300, question 305, runbook 310, events 315, runtime 320,
// workspace 325, worktree 330, agent 334, secrets 335, queue 340, autopilot 342, plan 345, pr 350, machine 355, insights 360, cloud 365, alerts 366, limits 367, approvals 368, pace 372, data 374
type family struct {
	name  string // the first word of the commands
	order int    // the place of its usage lines in the usage text
	usage string // the usage lines, as in usageHead, with a new line at the end
	// usageFn builds the usage lines when usage is empty. A family whose commands register in other files uses it.
	usageFn func() string
	// run does the command. Nil: main() runs the command before dispatch (digest, ticket, visor).
	run func(c *cli, ctx context.Context, args []string) error
	// local: the commands act on this machine, so they use the local daemon also in client mode.
	local bool
}

// usageLines gives the usage lines of the family.
func (f family) usageLines() string {
	if f.usageFn != nil {
		return f.usageFn()
	}
	return f.usage
}

var families = map[string]family{}

// addFamily registers a family. It panics when the name or the order is taken.
func addFamily(f family) {
	if _, ok := families[f.name]; ok {
		panic("oversire: the family " + f.name + " is registered twice")
	}
	for _, o := range families {
		if o.order == f.order {
			panic(fmt.Sprintf("oversire: the families %s and %s have the order %d", o.name, f.name, f.order))
		}
	}
	families[f.name] = f
}

// usageText is the usage head, the usage of each family by order, and the usage tail.
func usageText() string {
	list := make([]family, 0, len(families))
	for _, f := range families {
		list = append(list, f)
	}
	slices.SortFunc(list, func(a, b family) int { return cmp.Compare(a.order, b.order) })
	var b strings.Builder
	b.WriteString(usageHead)
	for _, f := range list {
		b.WriteString(f.usageLines())
	}
	b.WriteString(usageTail)
	return b.String()
}

// unknownCommand is the error for a word that no family owns.
func unknownCommand(cmd string) error {
	return &exitError{2, fmt.Errorf("unknown command %q\n\n%s", cmd, usageText())}
}

// renamed maps the commands of oversire-runner to the new commands.
var renamed = map[string]string{
	"run":       "oversire daemon run",
	"install":   "oversire daemon install",
	"uninstall": "oversire daemon uninstall",
	"pair":      "oversire hub pair",
}

// exitError ends the program with a code.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// errSilent ends the program without a message. The command printed its own.
var errSilent = errors.New("")

type cli struct {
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
	migrate func(context.Context) (migrate.Report, error)
	exe     string
	home    string
	wd      string                                                                // the working folder of the review command; empty is the folder of the process
	git     func(ctx context.Context, dir string, args ...string) (string, error) // runs git; nil is the real git
	tty     func(io.Writer) bool                                                  // tells if out is a terminal; nil checks the file
	getenv  func(string) string                                                   // reads the env; nil is os.Getenv
	atStop  func()                                                                // waits for work that must not stop in the middle; serveTasks sets it
	atExit  func()                                                                // closes core.db and telemetry.db; serveTasks sets it
	moved   fleet.Result                                                          // the move that ended run, with errMoved
	restart func(exe string) error                                                // starts the new binary; nil is restart
	updater func(exe string) *selfupdate.Updater                                  // makes the updater; nil is the real one
	clock   func() time.Time                                                      // the clock of the CI printer; nil is time.Now
	zone    *time.Location                                                        // the zone of printed clock times; nil is time.Local
	browse  func(url string) error                                                // opens a web page; nil runs open (macOS) or xdg-open (Linux)
	apps    []string                                                              // the places of OverSire.app; nil is the Applications folders
	bundle  bundleRunner                                                          // runs the binary of the app; nil is proc.Local

	findOrca func() (string, bool) // finds the Orca CLI of this machine; newCLI sets it from orca.FindCLI
}

// newUpdater makes the updater of this binary. On a Mac, it moves to ~/.local/bin when the folder is not writable.
// A test daemon with a home override never moves.
func (c *cli) newUpdater() *selfupdate.Updater {
	if c.updater != nil {
		return c.updater(c.exe)
	}
	u := selfupdate.NewUpdater(&http.Client{Timeout: 5 * time.Minute}, proc.Local{}, selfupdate.LatestURL, version, goruntime.GOOS, goruntime.GOARCH, c.exe)
	if goruntime.GOOS == "darwin" && config.Home() == "" {
		u = u.WithUserBin(filepath.Join(c.home, ".local", "bin"))
	}
	return u
}

func (c *cli) restartTo(exe string) error {
	if c.restart != nil {
		return c.restart(exe)
	}
	return restart(exe)
}

func (c *cli) env(key string) string {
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

func (c *cli) agentSession() harnessSession {
	return harnessSessionOf(c.env)
}

// orcaEnv gives the env value of key, or "" in an OpenCode shell. An OpenCode shell runs in the shared OpenCode
// service, so its Orca values name the pane that started the service, not this session.
func (c *cli) orcaEnv(key string) string {
	if h := c.agentSession().harness; h == (hooks.OpenCode{}).Name() || h == (hooks.OpenCode{Agent: "opencode2"}).Name() {
		return ""
	}
	return c.env(key)
}

func (c *cli) stderr() io.Writer {
	if c.errOut == nil {
		return os.Stderr
	}
	return c.errOut
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText())
		os.Exit(2)
	}
	if os.Args[1] == "hook" {
		// The hook of an agent CLI: it must be fast and always exit 0.
		_ = hookCLI().hook(context.Background(), os.Args[2:])
		os.Exit(0)
	}
	if os.Args[1] == "visor" {
		// The holders and the hooks of the visor sessions run this. It makes no config folder.
		exit(visorCLI(os.Args[2:]))
	}
	if os.Args[1] == "arbor" && len(os.Args) > 2 && os.Args[2] == "worker" {
		// The Arbor hub starts it as a child process for each workspace. It makes no config folder.
		exit(arborWorker(os.Args[3:]))
	}
	if os.Args[1] == "ticket" {
		// The skill runs it each time it loads, so it makes no config folder.
		exit(ticketCLI().ticket(os.Args[2:]))
	}
	if os.Args[1] == "digest" {
		// digest also runs on hosts without a daemon setup, so it makes no config folder.
		exit(digestCLI().digest(os.Args[2:]))
	}
	c, err := newCLI()
	if err != nil {
		fmt.Fprintln(os.Stderr, "oversire:", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	exit(c.dispatch(ctx, os.Args[1:]))
}

func (c *cli) dispatch(ctx context.Context, args []string) error {
	cmd, rest := args[0], args[1:]
	ctx = obs.WithTrace(ctx, obs.EnvironTrace())
	if f, ok := families[cmd]; ok && f.run != nil {
		c.local = c.local || f.local
		return f.run(c, ctx, rest)
	}
	switch {
	case cmd == "version" || cmd == "--version" || cmd == "-v":
		fmt.Fprintln(c.out, version)
		return nil
	case cmd == "help" || cmd == "--help" || cmd == "-h":
		return c.help(ctx, rest)
	case renamed[cmd] != "":
		return &exitError{2, fmt.Errorf("%q is now %q.", cmd, renamed[cmd])}
	}
	return unknownCommand(cmd)
}

func exit(err error) {
	if err == nil {
		os.Exit(0)
	}
	if !errors.Is(err, errSilent) {
		fmt.Fprintln(os.Stderr, "oversire:", err)
	}
	var e *exitError
	if errors.As(err, &e) {
		os.Exit(e.code)
	}
	os.Exit(1)
}

func digestCLI() *cli {
	home, _ := os.UserHomeDir()
	return &cli{out: os.Stdout, home: home, local: true}
}

func newCLI() (*cli, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	paths := config.Paths{Dir: dir}
	run := proc.Local{}
	level := new(slog.LevelVar)
	logs := obs.NewBook(os.Stderr, level)
	log := slog.New(logs)
	slog.SetDefault(log) // the lines of packages with no logger are redacted too
	c := &cli{
		paths:   paths,
		in:      os.Stdin,
		out:     os.Stdout,
		log:     log,
		logBook: logs,
		level:   level,
		cmds:    proc.NewLogged(log),
		secrets: secret.New(run, goruntime.GOOS, secret.Daemon, paths.Token(), exec.LookPath),
		service: service.NewManager(goruntime.GOOS, home, os.Getuid(), exe, run),
		exe:     exe,
		home:    home,

		findOrca: func() (string, bool) { return orca.FindCLI(exec.LookPath) },
	}
	if config.Home() != "" {
		// A home override runs beside the real install. It must not change the machine service.
		return c, os.MkdirAll(dir, 0o700)
	}
	c.migrate = func(ctx context.Context) (migrate.Report, error) {
		layout, err := migrate.Layouts()
		if err != nil {
			return migrate.Report{}, err
		}
		legacyDir, _ := config.LegacyDir()
		old := secret.New(run, goruntime.GOOS, secret.Legacy, filepath.Join(legacyDir, "token"), exec.LookPath)
		m := migrate.NewMigrator(layout, goruntime.GOOS, c.service, old, c.secrets, run, log.Info)
		r, err := m.Run(ctx)
		if err == nil {
			err = os.MkdirAll(dir, 0o700)
		}
		return r, err
	}
	return c, nil
}

// setup migrates an oversire-runner install, then loads the config. A new install gets the role serve.
func (c *cli) setup(ctx context.Context) (config.Config, error) {
	if c.migrate != nil {
		r, err := c.migrate(ctx)
		if err != nil {
			return config.Config{}, err
		}
		for _, n := range r.Notes {
			c.log.Warn(n)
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
		c.log.Info("machine name set", "name", cfg.Name)
	}
	if c.level != nil {
		l, err := cfg.LogLevel(os.Getenv("OVERSIRE_LOG_LEVEL"))
		if err != nil {
			c.log.Warn("log level", "err", err)
		}
		c.level.Set(l)
	}
	return cfg, nil
}
