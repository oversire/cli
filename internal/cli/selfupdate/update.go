// Package selfupdate replaces the CLI with the latest GitHub release.
package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/fleet"
)

const (
	// LatestURL redirects to releases/tag/<tag>. It is not an API call, so the limit of 60 calls in one hour does not apply.
	LatestURL = "https://github.com/oversire/cli/releases/latest"
	TeamID    = "Q56WK6TB88"
	maxSize   = 200 << 20
)

// Doer sends one HTTP request.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Runner runs one child process.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)
}

var _ fleet.Checker = (*Updater)(nil)

// Updater finds, checks and installs a release.
type Updater struct {
	http    Doer
	run     Runner
	api     string
	version string
	goos    string
	goarch  string
	exe     string
	userBin string
}

// NewUpdater replaces exe, the path of the running binary.
func NewUpdater(http Doer, run Runner, api, version, goos, goarch, exe string) *Updater {
	return &Updater{http: http, run: run, api: api, version: version, goos: goos, goarch: goarch, exe: exe}
}

// WithUserBin sets the folder for a move when the folder of the binary is not writable. "" turns the move off.
func (u *Updater) WithUserBin(dir string) *Updater {
	u.userBin = dir
	return u
}

// Check installs a newer release. Latest is set also when the install fails.
func (u *Updater) Check(ctx context.Context) (fleet.Result, error) {
	if u.version == "dev" || u.version == "" {
		return fleet.Result{}, fleet.ErrDev
	}
	tag, download, err := u.latest(ctx)
	if err != nil {
		return fleet.Result{}, err
	}
	version := strings.TrimPrefix(tag, "v")
	r := fleet.Result{Latest: version}
	if !app.Newer(tag, u.version) {
		return r, nil
	}
	name := ArchiveName(version, u.goos, u.goarch)
	sums, err := u.get(ctx, download+"checksums.txt")
	if err != nil {
		return r, err
	}
	archive, err := u.get(ctx, download+name)
	if err != nil {
		return r, fmt.Errorf("update: release %s has no %s: %w", tag, name, err)
	}
	if err := VerifyChecksum(sums, name, archive); err != nil {
		return r, err
	}
	bin, err := Extract(archive, u.binaryName(), u.goos == "windows")
	if err != nil {
		return r, err
	}
	exe, err := u.replace(ctx, bin)
	if err != nil {
		return r, err
	}
	r.Installed = version
	if exe != "" {
		r.Exe, r.From = exe, u.exe
	}
	return r, nil
}

func (u *Updater) binaryName() string {
	if u.goos == "windows" {
		return "oversire.exe"
	}
	return "oversire"
}

// latest follows the redirect of the latest URL to .../releases/tag/<tag>. download is the folder of the release files.
func (u *Updater) latest(ctx context.Context) (tag, download string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.api, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("User-Agent", "oversire-cli/"+u.version)
	resp, err := u.http.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("update: cannot reach GitHub: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Request == nil {
		return "", "", fmt.Errorf("update: GitHub answered %s for %s. Try again later", resp.Status, u.api)
	}
	final := resp.Request.URL.String()
	base, tag, ok := strings.Cut(final, "/releases/tag/")
	if !ok || tag == "" || strings.Contains(tag, "/") {
		return "", "", fmt.Errorf("update: %s gave no release tag (%s)", u.api, final)
	}
	return tag, base + "/releases/download/" + tag + "/", nil
}

func (u *Updater) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "oversire-cli/"+u.version)
	resp, err := u.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("update: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("update: GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxSize))
}

// replace installs the new binary next to the old one. When that folder is not writable, it puts the
// binary in userBin and gives its path. The old file stays as it is. An install in place gives "".
func (u *Updater) replace(ctx context.Context, bin []byte) (string, error) {
	err := u.put(ctx, bin, u.exe)
	var we *fleet.WriteError
	if !errors.As(err, &we) || u.userBin == "" {
		return "", err
	}
	moved := filepath.Join(u.userBin, u.binaryName())
	if err := os.MkdirAll(u.userBin, 0o755); err != nil {
		we.Move, we.Err = u.userBin, err
		return "", we
	}
	if err := u.put(ctx, bin, moved); err != nil {
		we.Move, we.Err = u.userBin, err
		return "", we
	}
	return moved, nil
}

// put writes the new binary next to exe, checks it and renames it into place.
func (u *Updater) put(ctx context.Context, bin []byte, exe string) error {
	next := exe + ".new"
	if err := os.WriteFile(next, bin, 0o755); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return &fleet.WriteError{Dir: filepath.Dir(exe), Exe: exe, Err: err}
		}
		return fmt.Errorf("update: %w", err)
	}
	if u.goos == "darwin" {
		if err := SignedByTeam(ctx, u.run, next); err != nil {
			_ = os.Remove(next)
			return err
		}
	}
	old := exe + ".old"
	if u.goos == "windows" {
		// Windows cannot rename over a running binary, but it can rename the running binary.
		_ = os.Remove(old)
		if err := os.Rename(exe, old); err != nil {
			return fmt.Errorf("update: %w", err)
		}
	}
	err := os.Rename(next, exe)
	if err != nil && u.goos == "windows" {
		err = errors.Join(err, os.Rename(old, exe)) // a virus scanner can hold the new file
	}
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	return nil
}

// SignedByTeam checks the code signature of file and its Team ID (macOS).
func SignedByTeam(ctx context.Context, run Runner, file string) error {
	if _, stderr, err := run.Run(ctx, "/usr/bin/codesign", []string{"--verify", "--strict", file}, nil); err != nil {
		return fmt.Errorf("update: the signature is not valid: %s", strings.TrimSpace(string(stderr)))
	}
	_, stderr, err := run.Run(ctx, "/usr/bin/codesign", []string{"-dv", file}, nil)
	if err != nil || !slices.Contains(strings.Split(string(stderr), "\n"), "TeamIdentifier="+TeamID) {
		return fmt.Errorf("update: the binary is not signed by team %s", TeamID)
	}
	return nil
}

// ArchiveName is the goreleaser archive of one platform.
func ArchiveName(version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("oversire_%s_%s_%s%s", version, goos, goarch, ext)
}

// VerifyChecksum checks data against the sha256 line of name in checksums.txt.
func VerifyChecksum(sums []byte, name string, data []byte) error {
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	s := bufio.NewScanner(bytes.NewReader(sums))
	for s.Scan() {
		f := strings.Fields(s.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			if !strings.EqualFold(f[0], got) {
				return fmt.Errorf("update: the checksum of %s does not agree", name)
			}
			return nil
		}
	}
	return fmt.Errorf("update: checksums.txt has no %s", name)
}

// Extract gives the file with the base name name of a tar.gz, or of a zip.
func Extract(archive []byte, name string, isZip bool) ([]byte, error) {
	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, fmt.Errorf("update: %w", err)
		}
		for _, f := range zr.File {
			if path.Base(f.Name) == name {
				r, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer r.Close()
				return io.ReadAll(io.LimitReader(r, maxSize))
			}
		}
		return nil, fmt.Errorf("update: the archive has no %s", name)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("update: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("update: the archive has no %s", name)
		}
		if err != nil {
			return nil, fmt.Errorf("update: %w", err)
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == name {
			return io.ReadAll(io.LimitReader(tr, maxSize))
		}
	}
}
