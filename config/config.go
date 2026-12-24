// Package config holds the files of the daemon in <config dir>/oversire/daemon/.
// The app owns the other files in <config dir>/oversire/. The daemon never writes them.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Roles of a daemon.
const (
	RoleServe  = "serve"  // serve clients on loopback and Tailscale
	RoleRunner = "runner" // do work orders from the hub
)

// homeEnv overrides the config folder. legacyHomeEnv is the old name; it stays for one release.
const (
	homeEnv       = "OVERSIRE_DAEMON_HOME"
	legacyHomeEnv = "OVERSIRE_RUNNER_HOME"
)

// Home gives the override folder of OVERSIRE_DAEMON_HOME, or of OVERSIRE_RUNNER_HOME.
func Home() string {
	if d := os.Getenv(homeEnv); d != "" {
		return d
	}
	return os.Getenv(legacyHomeEnv)
}

// Dir is ~/.config/oversire/daemon on macOS and Linux, %AppData%\oversire\daemon on Windows.
func Dir() (string, error) {
	if d := Home(); d != "" {
		return d, nil
	}
	return configRoot("oversire", "daemon")
}

// LegacyDir is the config folder of oversire-runner.
func LegacyDir() (string, error) { return configRoot("oversire-runner") }

func configRoot(parts ...string) (string, error) {
	if runtime.GOOS == "windows" {
		d, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(append([]string{d}, parts...)...), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(append([]string{home, ".config"}, parts...)...), nil
}

// DefaultMaxSessions is the default of Config.MaxSessions.
const DefaultMaxSessions = 2

// DataDir is ~/.local/share/oversire on macOS and Linux, %LocalAppData%\oversire on Windows.
// With a home override, it is the data folder in that folder.
func DataDir() (string, error) {
	if d := Home(); d != "" {
		return filepath.Join(d, "data"), nil
	}
	return dataRoot("oversire")
}

// LegacyDataDir is the data folder of oversire-runner.
func LegacyDataDir() (string, error) { return dataRoot("oversire-runner") }

func dataRoot(name string) (string, error) {
	if runtime.GOOS == "windows" {
		d, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(d, name), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", name), nil
}

// ServeConfig sets the listeners of the serve role.
type ServeConfig struct {
	Port      int   `json:"port,omitempty"`      // DefaultPort when zero
	Tailscale *bool `json:"tailscale,omitempty"` // true when nil
	HTTPS     bool  `json:"https,omitempty"`     // the web app also has an HTTPS address through `tailscale serve`
}

// DefaultPort is the daemon port on loopback and Tailscale.
const DefaultPort = 7690

func (s ServeConfig) ListenPort() int {
	if s.Port > 0 {
		return s.Port
	}
	return DefaultPort
}

func (s ServeConfig) UseTailscale() bool { return s.Tailscale == nil || *s.Tailscale }

// Config is the setup of this daemon. The hub token is not here; package secret holds it.
type Config struct {
	Hub       string   `json:"hub,omitempty"`
	Device    string   `json:"device,omitempty"`
	Name      string   `json:"name,omitempty"`
	Roles     []string `json:"roles,omitempty"`
	KeepAwake bool     `json:"keepAwake,omitempty"`
	// MaxSessions is the maximum of oversire sessions that run at the same time. Zero is DefaultMaxSessions.
	MaxSessions int `json:"maxSessions,omitempty"`
	// DataDir holds the worktrees and transcripts of the oversire runtime. Empty is DataDir().
	DataDir string        `json:"dataDir,omitempty"`
	Serve   *ServeConfig  `json:"serve,omitempty"`
	Log     *LogConfig    `json:"log,omitempty"`
	Review  *ReviewConfig `json:"review,omitempty"`
	Hooks   *HooksConfig  `json:"hooks,omitempty"`
	Verify  *VerifyConfig `json:"verify,omitempty"`
	App     *AppConfig    `json:"app,omitempty"`
	Arbor   *ArborConfig  `json:"arbor,omitempty"`
}

// ArborConfig sets the Arbor hub of this machine.
type ArborConfig struct {
	// Enabled turns the Arbor hub on or off. nil is on, but off for a test daemon with no own home.
	Enabled *bool `json:"enabled,omitempty"`
	// Home is an absolute ARBOR_HOME for an own hub (a test daemon). Empty: the shared hub of the user.
	Home string `json:"home,omitempty"`
}

// ArborOn tells if the Arbor hub is on. override is true for a daemon with an own config home.
// An explicit Enabled wins. Else it is on, but off for an override with no Arbor home.
func (c Config) ArborOn(override bool) bool {
	if c.Arbor != nil && c.Arbor.Enabled != nil {
		return *c.Arbor.Enabled
	}
	return !override || c.ArborHome() != ""
}

// ArborHome gives the ARBOR_HOME of an own hub. Empty: the shared hub of the user.
func (c Config) ArborHome() string {
	if c.Arbor == nil {
		return ""
	}
	return c.Arbor.Home
}

// AppConfig sets how the daemon treats the OverSire app on this Mac.
type AppConfig struct {
	// AutoOpen lets the daemon open the app for an app call when it is closed. nil is on.
	AutoOpen *bool `json:"autoOpen,omitempty"`
}

// AppAutoOpen tells if the daemon opens the app for an app call. The default is on.
func (c Config) AppAutoOpen() bool {
	return c.App == nil || c.App.AutoOpen == nil || *c.App.AutoOpen
}

// HooksConfig sets the agent hooks of this machine.
type HooksConfig struct {
	// CIRedirect turns the refusal of CI polls on or off. nil is on.
	CIRedirect *bool `json:"ciRedirect,omitempty"`
	// VerifyRedirect turns the refusal of test and build commands on or off. nil is on.
	VerifyRedirect *bool `json:"verifyRedirect,omitempty"`
	// Removed lists the harnesses whose hooks the user removed. The daemon does not install them again.
	Removed []string `json:"removed,omitempty"`
}

// HooksRemoved gives the harnesses whose hooks the user removed.
func (c Config) HooksRemoved() []string {
	if c.Hooks == nil {
		return nil
	}
	return c.Hooks.Removed
}

// CIRedirect tells if the hooks refuse gh and glab CI polls. The default is on.
func (c Config) CIRedirect() bool {
	return c.Hooks == nil || c.Hooks.CIRedirect == nil || *c.Hooks.CIRedirect
}

// VerifyRedirect tells if the hooks refuse test and build commands. The default is on.
func (c Config) VerifyRedirect() bool {
	return c.Hooks == nil || c.Hooks.VerifyRedirect == nil || *c.Hooks.VerifyRedirect
}

// VerifyConfig sets the Verify broker of this machine.
type VerifyConfig struct {
	Slots      int      `json:"slots,omitempty"`      // heavy slots; 0 is DefaultVerifySlots
	TimeoutMin int      `json:"timeoutMin,omitempty"` // 0 is 60
	Background *bool    `json:"background,omitempty"` // nil is true
	Env        []string `json:"env,omitempty"`        // env var names in each key
	KeepDays   int      `json:"keepDays,omitempty"`   // 0 is 35
	// TakeRemote lets other machines send runs here. nil is false.
	TakeRemote *bool `json:"takeRemote,omitempty"`
}

// Defaults of the Verify broker.
const (
	DefaultVerifySlots    = 2
	DefaultVerifyTimeout  = 60 * time.Minute
	DefaultVerifyKeepDays = 35
)

func (c Config) VerifySlots() int {
	if c.Verify == nil || c.Verify.Slots <= 0 {
		return DefaultVerifySlots
	}
	return c.Verify.Slots
}

func (c Config) VerifyTimeout() time.Duration {
	if c.Verify == nil || c.Verify.TimeoutMin <= 0 {
		return DefaultVerifyTimeout
	}
	return time.Duration(c.Verify.TimeoutMin) * time.Minute
}

func (c Config) VerifyBackground() bool {
	return c.Verify == nil || c.Verify.Background == nil || *c.Verify.Background
}

// VerifyEnv gives the env var names that each key covers.
func (c Config) VerifyEnv() []string {
	if c.Verify == nil {
		return nil
	}
	return c.Verify.Env
}

// VerifyTakeRemote tells if this machine takes runs from other machines. The default is off.
func (c Config) VerifyTakeRemote() bool {
	return c.Verify != nil && c.Verify.TakeRemote != nil && *c.Verify.TakeRemote
}

func (c Config) VerifyKeep() time.Duration {
	if c.Verify == nil || c.Verify.KeepDays <= 0 {
		return DefaultVerifyKeepDays * 24 * time.Hour
	}
	return time.Duration(c.Verify.KeepDays) * 24 * time.Hour
}

// ReviewConfig sets the review gate.
type ReviewConfig struct {
	// Order is the merge order of the repos of a group, for example [agent-binder, cli, oversire, cloud].
	// Repos that it does not name come after, in alphabetic order.
	Order []string `json:"order,omitempty"`
}

// LogConfig sets the daemon log.
type LogConfig struct {
	// Level is debug, info, warn or error. Empty is info.
	Level string `json:"level,omitempty"`
}

// LogLevel is env (OVERSIRE_LOG_LEVEL) when it is set, else log.level, else info.
func (c Config) LogLevel(env string) (slog.Level, error) {
	text := env
	if text == "" && c.Log != nil {
		text = c.Log.Level
	}
	var l slog.Level
	if text == "" {
		return slog.LevelInfo, nil
	}
	if err := l.UnmarshalText([]byte(text)); err != nil {
		return slog.LevelInfo, fmt.Errorf("log level %q: use debug, info, warn or error", text)
	}
	return l, nil
}

// Has tells if the config has role.
func (c Config) Has(role string) bool { return slices.Contains(c.Roles, role) }

// Paired tells if this daemon has a hub device.
func (c Config) Paired() bool { return c.Device != "" }

// Machine is Name, or ShortHost when Name is not set. The daemon sets Name at its first start (OVERSIRE-413).
func (c Config) Machine() string {
	if c.Name != "" {
		return c.Name
	}
	return ShortHost()
}

// ShortHost is the host name up to the first dot. On macOS with no HostName, the host name changes
// with the network, for example mbp.local or mbp.<tailnet>.ts.net. The part before the dot stays.
func ShortHost() string {
	h, _ := os.Hostname()
	return shortHost(h)
}

func shortHost(h string) string {
	if i := strings.IndexByte(h, '.'); i > 0 {
		return h[:i]
	}
	return h
}

// ServeOrDefault is Serve, or the zero ServeConfig.
func (c Config) ServeOrDefault() ServeConfig {
	if c.Serve != nil {
		return *c.Serve
	}
	return ServeConfig{}
}

// Sessions is MaxSessions, or DefaultMaxSessions when it is not set.
func (c Config) Sessions() int {
	if c.MaxSessions > 0 {
		return c.MaxSessions
	}
	return DefaultMaxSessions
}

// Data is DataDir, or DataDir() when it is not set.
func (c Config) Data() (string, error) {
	if c.DataDir != "" {
		return c.DataDir, nil
	}
	return DataDir()
}

// Paths names the files in one config dir.
type Paths struct{ Dir string }

func (p Paths) Config() string  { return filepath.Join(p.Dir, "config.json") }
func (p Paths) State() string   { return filepath.Join(p.Dir, "state.json") }
func (p Paths) Allow() string   { return filepath.Join(p.Dir, "allow.json") }
func (p Paths) Journal() string { return filepath.Join(p.Dir, "orders.json") }
func (p Paths) Token() string   { return filepath.Join(p.Dir, "token") }

// Approvals is the copy of the approval settings. The hook reads it with no network.
func (p Paths) Approvals() string { return filepath.Join(p.Dir, "approvals.json") }

// Pace holds the pace settings. Home owns them. The hook reads the file with no network.
func (p Paths) Pace() string { return filepath.Join(p.Dir, "pace.json") }

// ApprovalSwitches holds the session ids with Keep going off.
func (p Paths) ApprovalSwitches() string { return filepath.Join(p.Dir, "approvals-sessions.json") }

// Settings is the file of the shared settings of the home.
func (p Paths) Settings() string { return filepath.Join(p.Dir, "settings.json") }

// LoadConfig gives ok false when the config file is missing.
func (p Paths) LoadConfig() (c Config, ok bool, err error) {
	b, err := os.ReadFile(p.Config())
	if errors.Is(err, os.ErrNotExist) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	err = json.Unmarshal(b, &c)
	return c, err == nil, err
}

func (p Paths) SaveConfig(c Config) error { return WriteJSON(p.Config(), c) }

// WriteFile writes data through a temporary file and a rename, so a crash never leaves half a file.
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// WriteJSON writes v and a newline with mode 0600 through WriteFile.
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteFile(path, append(b, '\n'), 0o600)
}
