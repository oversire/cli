package service

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type record struct {
	calls     [][]string
	bootFails int // bootstrap fails this many times
}

func (r *record) Run(_ context.Context, exe string, args []string, _ []byte) ([]byte, []byte, error) {
	r.calls = append(r.calls, append([]string{exe}, args...))
	if exe == "launchctl" && args[0] == "bootstrap" && r.bootFails > 0 {
		r.bootFails--
		return nil, []byte("Bootstrap failed: 5: Input/output error"), errors.New("exit status 5")
	}
	if exe == "launchctl" && args[0] == "print" {
		return []byte("\tstate = running\n"), nil, nil
	}
	if exe == "systemctl" && args[1] == "is-active" {
		return []byte("active\n"), nil, nil
	}
	return nil, nil, nil
}

func (r *record) has(call ...string) bool {
	return slices.ContainsFunc(r.calls, func(c []string) bool { return slices.Equal(c, call) })
}

func TestLaunchdPlist(t *testing.T) {
	p := LaunchdPlist(Current().Label, "/opt/o&r/oversire", "/Users/ada/Library/Logs/oversire-daemon.log", "/Users/a&da/bin:/usr/bin")
	for _, want := range []string{
		"<string>com.oversire.daemon</string>",
		"<string>com.oversire.daemon</string>", "<string>/opt/o&amp;r/oversire</string>\n\t\t<string>daemon</string>\n\t\t<string>run</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<true/>",
		"<key>ThrottleInterval</key>\n\t<integer>30</integer>",
		"<key>ProcessType</key>\n\t<string>Interactive</string>",
		"<string>/Users/ada/Library/Logs/oversire-daemon.log</string>",
		"<key>EnvironmentVariables</key>\n\t<dict>\n\t\t<key>PATH</key>\n\t\t<string>/Users/a&amp;da/bin:/usr/bin</string>",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("plist has no %q", want)
		}
	}
}

func TestLaunchPath(t *testing.T) {
	m := NewManager("darwin", "/Users/ada", 501, "/x/oversire", &record{})
	p := m.LaunchPath()
	for _, want := range []string{"/Users/ada/.local/bin:/Users/ada/.local/share/mise/shims:/opt/homebrew/bin", ":/usr/sbin:/sbin"} {
		if !strings.Contains(p, want) {
			t.Errorf("path %q has no %q", p, want)
		}
	}
	if !strings.HasPrefix(p, "/Users/ada/.local/bin:") || !strings.HasSuffix(p, "/usr/sbin:/sbin") {
		t.Errorf("path %q", p)
	}
}

func TestManagerAt(t *testing.T) {
	m := NewManager("darwin", t.TempDir(), 501, "/x/oversire", &record{})
	at := m.At("/y/oversire")
	if !strings.Contains(at.Template(), "<string>/y/oversire</string>") {
		t.Fatal("At does not use the new exe")
	}
	if !strings.Contains(m.Template(), "<string>/x/oversire</string>") || strings.Contains(m.Template(), "/y/oversire") {
		t.Fatal("At changed the first manager")
	}
}

func TestSystemdUnit(t *testing.T) {
	u := SystemdUnit("/home/ada/bin/oversire")
	for _, want := range []string{`ExecStart="/home/ada/bin/oversire" daemon run`, "Restart=always", "RestartSec=30", "WantedBy=default.target"} {
		if !strings.Contains(u, want) {
			t.Errorf("unit has no %q", want)
		}
	}
}

func TestSchtasksArgs(t *testing.T) {
	got := SchtasksCreateArgs(Current().Task, `C:\Program Files\oversire.exe`)
	want := []string{"/Create", "/SC", "ONLOGON", "/TN", "OverSireDaemon", "/TR", `"C:\Program Files\oversire.exe" daemon run`, "/F"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestDarwin(t *testing.T) {
	home := t.TempDir()
	r := &record{}
	m := NewManager("darwin", home, 501, "/usr/local/bin/oversire-runner", r)
	ctx := context.Background()
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.PlistPath()); err != nil {
		t.Fatal(err)
	}
	if !r.has("launchctl", "bootstrap", "gui/501", m.PlistPath()) {
		t.Fatalf("calls %q", r.calls)
	}
	if s := m.Status(ctx); !s.Installed || !s.Running {
		t.Fatal(s)
	}
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.has("launchctl", "bootout", "gui/501/com.oversire.daemon") {
		t.Fatalf("calls %q", r.calls)
	}
	if _, err := os.Stat(m.PlistPath()); err == nil {
		t.Fatal("plist after uninstall")
	}
}

func TestLinux(t *testing.T) {
	home := t.TempDir()
	r := &record{}
	m := NewManager("linux", home, 1000, "/usr/bin/oversire-runner", r)
	ctx := context.Background()
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.has("systemctl", "--user", "daemon-reload") || !r.has("systemctl", "--user", "enable", "--now", "oversire-daemon.service") {
		t.Fatalf("calls %q", r.calls)
	}
	if s := m.Status(ctx); !s.Installed || !s.Running {
		t.Fatal(s)
	}
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.UnitPath()); err == nil {
		t.Fatal("unit after uninstall")
	}
}

func TestWindows(t *testing.T) {
	r := &record{}
	m := NewManager("windows", t.TempDir(), 0, `C:\o\oversire-runner.exe`, r)
	ctx := context.Background()
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.has(append([]string{"schtasks"}, SchtasksCreateArgs(Current().Task, `C:\o\oversire-runner.exe`)...)...) {
		t.Fatalf("calls %q", r.calls)
	}
	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if !r.has("schtasks", "/Delete", "/TN", "OverSireDaemon", "/F") {
		t.Fatalf("calls %q", r.calls)
	}
}

func TestDarwinBootstrapAgain(t *testing.T) {
	r := &record{bootFails: 2}
	m := NewManager("darwin", t.TempDir(), 501, "/x/oversire", r)
	var slept int
	m.sleep = func(time.Duration) { slept++ }
	if err := m.Install(context.Background()); err != nil || slept != 2 {
		t.Fatal(err, slept)
	}
	r.bootFails = 99
	if err := m.Install(context.Background()); err == nil || !strings.Contains(err.Error(), "Input/output error") {
		t.Fatal(err)
	}
}

func TestDarwinOutdated(t *testing.T) {
	home := t.TempDir()
	m := NewManager("darwin", home, 501, "/usr/local/bin/oversire", &record{})
	ctx := context.Background()
	if m.Outdated() {
		t.Fatal("outdated without a plist")
	}
	old := strings.Replace(m.Template(), "Interactive", "Standard", 1)
	if err := writeFile(m.PlistPath(), old); err != nil {
		t.Fatal(err)
	}
	if !m.Outdated() {
		t.Fatal("a Standard plist is not outdated")
	}
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Outdated() {
		t.Fatal("outdated after Install")
	}
	noPath := strings.Replace(m.Template(), "\t<key>EnvironmentVariables</key>", "\t<key>Unused</key>", 1)
	if err := writeFile(m.PlistPath(), noPath); err != nil {
		t.Fatal(err)
	}
	if !m.Outdated() {
		t.Fatal("a plist from before the PATH is not outdated")
	}
	if err := m.Install(ctx); err != nil || m.Outdated() {
		t.Fatal("outdated after Install", err)
	}
	other := NewManager("darwin", home, 501, "/opt/other/oversire", &record{})
	if err := writeFile(other.PlistPath(), strings.Replace(m.Template(), "Interactive", "Standard", 1)); err != nil {
		t.Fatal(err)
	}
	if other.Outdated() {
		t.Fatal("a plist of another exe is outdated")
	}
	lin := NewManager("linux", home, 1000, "/usr/local/bin/oversire", &record{})
	if lin.Outdated() {
		t.Fatal("linux is outdated")
	}
}

func TestDarwinReload(t *testing.T) {
	home := t.TempDir()
	r := &record{}
	m := NewManager("darwin", home, 501, "/usr/local/bin/oversire", r)
	if err := m.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(m.ReloadPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<string>com.oversire.daemon-reload</string>", "<string>/usr/local/bin/oversire</string>",
		"<string>daemon</string>\n\t\t<string>reload-service</string>", "<key>RunAtLoad</key>\n\t<true/>",
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("plist has no %q", want)
		}
	}
	if strings.Contains(string(b), "KeepAlive") {
		t.Error("one-shot plist has KeepAlive")
	}
	if !r.has("launchctl", "bootstrap", "gui/501", m.ReloadPath()) || !r.has("launchctl", "bootout", "gui/501/com.oversire.daemon-reload") {
		t.Fatalf("calls %q", r.calls)
	}
	if r.has("launchctl", "bootout", "gui/501/com.oversire.daemon") {
		t.Fatal("Reload booted out the daemon")
	}
	if err := m.RemoveReload(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.ReloadPath()); err == nil {
		t.Fatal("one-shot plist remains")
	}
}
