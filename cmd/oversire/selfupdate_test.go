package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/cli/selfupdate"
	"github.com/oversire/cli/internal/cli/service"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/fleet"
)

// daemonAt is a serve config for the loopback port of srv.
func daemonAt(t *testing.T, srv *httptest.Server) config.Config {
	t.Helper()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(port) //nolint:errcheck // httptest gives a number
	return config.Config{Roles: []string{config.RoleServe}, Serve: &config.ServeConfig{Port: p}}
}

func TestAskUpdate(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   fleet.UpdateStatus
		err    error
	}{
		{"installed", http.StatusOK, `{"installed":"0.3.1","latest":"0.3.1"}`, fleet.UpdateStatus{Installed: "0.3.1", Latest: "0.3.1"}, nil},
		{"old daemon", http.StatusNotFound, `404 page not found`, fleet.UpdateStatus{}, errNoRoute},
		{"refused", http.StatusUnauthorized, `{"error":"member access only"}`, fleet.UpdateStatus{Error: "the daemon refused the update (401 member access only)"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The loopback guard of the daemon.
				if r.Header.Get("Content-Type") != "application/json" {
					http.Error(w, `{"error":"content type must be application/json"}`, http.StatusForbidden)
					return
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body)) //nolint:errcheck // test server
			}))
			defer srv.Close()
			got, err := askUpdate(context.Background(), daemonAt(t, srv))
			if err != c.err || got != c.want {
				t.Fatalf("got %#v %v, want %#v %v", got, err, c.want, c.err)
			}
		})
	}
}

// releaseFeed serves release 0.2.0 with a binary that holds "new".
type releaseFeed struct{ files map[string][]byte }

func newReleaseFeed(t *testing.T) *releaseFeed {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "oversire", Mode: 0o755, Size: 3, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write([]byte("new")) //nolint:errcheck // a buffer
	tw.Close()
	gz.Close()
	name := selfupdate.ArchiveName("0.2.0", "linux", "amd64")
	sum := sha256.Sum256(buf.Bytes())
	dl := "https://gh/o/cli/releases/download/v0.2.0/"
	return &releaseFeed{files: map[string][]byte{dl + name: buf.Bytes(), dl + "checksums.txt": []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n")}}
}

func (f *releaseFeed) Do(r *http.Request) (*http.Response, error) {
	if r.URL.String() == "https://gh/o/cli/releases/latest" {
		final, _ := http.NewRequest(r.Method, "https://gh/o/cli/releases/tag/v0.2.0", nil) //nolint:errcheck // a fixed URL
		return &http.Response{StatusCode: 200, Status: "200 OK", Body: io.NopCloser(strings.NewReader("")), Request: final}, nil
	}
	b, ok := f.files[r.URL.String()]
	if !ok {
		return &http.Response{StatusCode: 404, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
	return &http.Response{StatusCode: 200, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(b)), Request: r}, nil
}

func TestUpdateWithoutDaemonMoves(t *testing.T) {
	if goruntime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("folder modes")
	}
	c, out, run := testCLI(t, "")
	// No serve role: the command never asks a real daemon.
	if err := c.paths.SaveConfig(config.Config{Roles: []string{config.RoleRunner}, Name: "test"}); err != nil {
		t.Fatal(err)
	}
	c.home = t.TempDir()
	binDir := t.TempDir()
	exe := filepath.Join(binDir, "oversire")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(binDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(binDir, 0o755) })
	userBin := filepath.Join(c.home, ".local", "bin")
	c.exe = exe
	c.updater = func(exe string) *selfupdate.Updater {
		return selfupdate.NewUpdater(newReleaseFeed(t), run, "https://gh/o/cli/releases/latest", "0.1.0", "linux", "amd64", exe).WithUserBin(userBin)
	}
	c.service = service.NewManager("darwin", c.home, 501, exe, run)
	if err := os.MkdirAll(filepath.Dir(c.service.PlistPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.service.PlistPath(), []byte(c.service.Template()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := c.update(context.Background()); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(userBin, "oversire")
	for _, want := range []string{"Updated to 0.2.0", "The binary is now " + moved, exe + " is an old copy", "sudo ln -sf " + moved + " " + exe} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q has no %q", out.String(), want)
		}
	}
	plist, err := os.ReadFile(c.service.PlistPath())
	if err != nil || !strings.Contains(string(plist), "<string>"+moved+"</string>") {
		t.Fatalf("plist %s %v", plist, err)
	}
	if !slices.ContainsFunc(run.calls, func(call []string) bool { return call[0] == "launchctl" && call[1] == "bootstrap" }) {
		t.Fatalf("calls %q", run.calls)
	}
}
