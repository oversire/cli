package update

import (
	"archive/tar"
	"bytes"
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
	name := ArchiveName(version, goruntime.GOOS, goruntime.GOARCH)
	sum := sha256.Sum256(f.archive)
	hexSum := hex.EncodeToString(sum[:])
	if badSum {
		hexSum = strings.Repeat("0", 64)
	}
	f.sums = fmt.Sprintf("%s  %s\n%s  oversire_%s_other_os.tar.gz\n", hexSum, name, strings.Repeat("1", 64), version)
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
		case "/releases/download/" + tag + "/" + name:
			_, _ = w.Write(f.archive)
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
	cmd := exec.Command(sh, "../install.sh")
	cmd.Env = append(os.Environ(), "OVERSIRE_RELEASES_URL="+f.srv.URL+"/releases", "OVERSIRE_INSTALL_DIR="+dir, "OVERSIRE_VERSION=")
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
