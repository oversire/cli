package selfupdate

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeReleases serves a release of oversire as GitHub does: latest redirects to the tag page.
type fakeReleases struct {
	srv     *httptest.Server
	mu      sync.Mutex
	got     []string
	archive []byte
	sums    string
}

func newFakeReleases(t *testing.T, version string, badSum bool) *fakeReleases {
	t.Helper()
	f := &fakeReleases{archive: tarGz(t, "oversire", "#!/bin/sh\necho "+version+"\n")}
	sum := sha256.Sum256(f.archive)
	hexSum := hex.EncodeToString(sum[:])
	if badSum {
		hexSum = strings.Repeat("0", 64)
	}
	// A test can tell the script that it runs on the other system.
	names := []string{ArchiveName(version, "darwin", goruntime.GOARCH), ArchiveName(version, "linux", goruntime.GOARCH)}
	f.sums = fmt.Sprintf("%s  oversire_%s_other_os.tar.gz\n", strings.Repeat("1", 64), version)
	for _, name := range names {
		f.sums += hexSum + "  " + name + "\n"
	}
	tag := "v" + version
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.got = append(f.got, r.URL.Path)
		f.mu.Unlock()
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/"+tag, http.StatusFound)
		case "/releases/tag/" + tag:
			fmt.Fprint(w, "release page")
		case "/releases/download/" + tag + "/" + names[0], "/releases/download/" + tag + "/" + names[1]:
			_, _ = w.Write(f.archive)
		case "/OverSire.zip":
			fmt.Fprint(w, "zip")
		case "/releases/download/" + tag + "/checksums.txt":
			fmt.Fprint(w, f.sums)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeReleases) paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

func tarGz(t *testing.T, name, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range [][2]string{{"LICENSE", "MIT\n"}, {name, body}} {
		if err := tw.WriteHeader(&tar.Header{Name: e[0], Mode: 0o644, Size: int64(len(e[1]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// runInstall runs install.sh against f and gives the install folder, the output and the error.
func runInstall(t *testing.T, f *fakeReleases, env ...string) (string, string, error) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	dir := filepath.Join(t.TempDir(), "bin")
	cmd := exec.Command(sh, "../../../install.sh")
	// No test installs an app, except on request, and then only from the fake release to a test folder.
	cmd.Env = append(os.Environ(), "OVERSIRE_RELEASES_URL="+f.srv.URL+"/releases", "OVERSIRE_INSTALL_DIR="+dir, "OVERSIRE_VERSION=",
		"OVERSIRE_NO_APP=1", "OVERSIRE_APP_URL="+f.srv.URL+"/OverSire.zip", "OVERSIRE_APP_DIR="+t.TempDir())
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return dir, string(out), err
}

func TestInstallScriptInstallsTheLatestRelease(t *testing.T) {
	f := newFakeReleases(t, "1.2.3", false)
	dir, out, err := runInstall(t, f)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	exe := filepath.Join(dir, "oversire")
	st, err := os.Stat(exe)
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("%v %v", st, err)
	}
	got, err := exec.Command(exe).Output()
	if err != nil || strings.TrimSpace(string(got)) != "1.2.3" {
		t.Fatalf("%q %v", got, err)
	}
	for _, want := range []string{"Installed oversire 1.2.3 in " + exe, "is not in PATH", "oversire client pair <host>", "oversire daemon install"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	// A pinned version needs no redirect.
	f.mu.Lock()
	f.got = nil
	f.mu.Unlock()
	if _, out, err := runInstall(t, f, "OVERSIRE_VERSION=v1.2.3"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if slices.Contains(f.paths(), "/releases/latest") {
		t.Fatal(f.paths())
	}
}

func TestInstallScriptRefusesABadChecksum(t *testing.T) {
	f := newFakeReleases(t, "1.2.3", true)
	dir, out, err := runInstall(t, f)
	if err == nil || !strings.Contains(out, "does not agree with checksums.txt") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "oversire")); !os.IsNotExist(err) {
		t.Fatal("a binary is installed:", err)
	}
	// A release with no archive for this platform.
	_, out, err = runInstall(t, f, "OVERSIRE_VERSION=9.9.9")
	if err == nil || !strings.Contains(out, "cannot download") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestInstallScriptNamesTheArchiveAsTheUpdater(t *testing.T) {
	f := newFakeReleases(t, "0.3.81", false)
	if _, out, err := runInstall(t, f); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := "/releases/download/v0.3.81/" + ArchiveName("0.3.81", goruntime.GOOS, goruntime.GOARCH)
	if !slices.Contains(f.paths(), want) {
		t.Fatalf("no %s in %v", want, f.paths())
	}
}

func TestInstallScriptInstallsTheApp(t *testing.T) {
	for _, c := range []struct {
		name, system, signed, noApp string
		there, installed, asked     bool
	}{
		{name: "macOS with no app", system: "Darwin", installed: true, asked: true},
		{name: "macOS with an app", system: "Darwin", there: true},
		{name: "Linux", system: "Linux"},
		{name: "a bad signature", system: "Darwin", signed: "exit 1", asked: true},
		{name: "OVERSIRE_NO_APP", system: "Darwin", noApp: "1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The system tools are fakes. The signature is good only for the requirement of our app.
			tools, apps := t.TempDir(), t.TempDir()
			opened := filepath.Join(tools, "opened")
			sign := cmp.Or(c.signed, `case "$*" in *com.oversire.app*Q56WK6TB88*) exit 0 ;; esac; exit 1`)
			for name, body := range map[string]string{
				"uname":    `case "$1" in -s) echo ` + c.system + ` ;; *) /usr/bin/uname "$@" ;; esac`,
				"ditto":    `mkdir -p "$4/OverSire.app/Contents"`,
				"codesign": sign,
				"spctl":    "exit 0",
				"open":     `echo "$1" >>"` + opened + `"`,
			} {
				if err := os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			app := filepath.Join(apps, "OverSire.app")
			kept := filepath.Join(app, "kept")
			if c.there {
				if err := os.MkdirAll(kept, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			f := newFakeReleases(t, "1.2.3", false)
			dir, out, err := runInstall(t, f, "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"),
				"OVERSIRE_APP_DIR="+apps, "OVERSIRE_NO_APP="+c.noApp)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if _, err := os.Stat(filepath.Join(dir, "oversire")); err != nil {
				t.Fatal("no CLI:", err)
			}
			_, err = os.Stat(app)
			if got := err == nil; got != (c.installed || c.there) {
				t.Fatalf("app %v\n%s", got, out)
			}
			if got := slices.Contains(f.paths(), "/OverSire.zip"); got != c.asked {
				t.Fatalf("download %v\n%s", got, out)
			}
			if got, _ := os.ReadFile(opened); (string(got) == app+"\n") != c.installed {
				t.Fatalf("opened %q\n%s", got, out)
			}
			if c.there {
				if _, err := os.Stat(kept); err != nil {
					t.Fatal("the app changed:", err)
				}
			}
			if !strings.HasSuffix(out, "/ui/\n") {
				t.Fatalf("no web address at the end:\n%s", out)
			}
		})
	}
}
