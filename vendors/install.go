package vendors

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/update"
	"github.com/oversire/cli/wire"
)

// The trust boundary is the SHA-256 of the archive: from the signed Trebi catalog, or from checksums.txt of the
// GitHub release.

const (
	catalogIndex = "https://catalog.trebi.ai/v1/index.json"
	maxIndex     = 4 << 20
	maxSignature = 4 << 10
	maxChecksums = 64 << 10
	maxArchive   = 64 << 20
	// installLimit ends a job whose server does not answer.
	installLimit = 10 * time.Minute
	// tempPrefix marks the temporary folders of the daemon. An app of release 1 deletes .staging-* and .old-* in the same folder.
	tempPrefix = ".daemon-"
)

// InstallerOptions are the parts that the Installer uses. All are necessary.
type InstallerOptions struct {
	HTTP         provider.HTTP // follows redirects; no call has a token
	Run          Runner
	Root         string // the vendors folder
	GOOS, GOARCH string
	UserAgent    string
	CatalogKey   ed25519.PublicKey
}

// Installer keeps the OverSire copies of the vendor CLIs in <Root>/<vendor>/<version>/<binary>.
type Installer struct {
	o      InstallerOptions
	probes prober

	mu   sync.Mutex
	jobs map[string]*job // by vendor
}

func NewInstaller(o InstallerOptions) *Installer {
	return &Installer{o: o, probes: prober{run: o.Run, environ: os.Getenv}, jobs: map[string]*job{}}
}

// job is one install or remove. change and err are set when done closes.
type job struct {
	kind   string // installing or removing
	done   chan struct{}
	change wire.VendorChange
	err    error
}

// start runs one job at a time for each vendor. A second call of the same kind gets the job that runs.
// The job goes on when the caller leaves. busy is the refusal of a call of the other kind.
func (in *Installer) start(ctx context.Context, vendor, binaryName, kind string,
	work func(context.Context) (wire.VendorChange, error)) (j *job, busy string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if j := in.jobs[vendor]; j != nil {
		if j.kind == kind {
			return j, ""
		}
		what := "A remove"
		if j.kind == "installing" {
			what = "An install"
		}
		return nil, what + " of " + binaryName + " runs. Try again when it ends."
	}
	j = &job{kind: kind, done: make(chan struct{})}
	in.jobs[vendor] = j
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), installLimit)
		defer cancel()
		j.change, j.err = work(ctx)
		in.mu.Lock()
		delete(in.jobs, vendor)
		in.mu.Unlock()
		close(j.done)
	}()
	return j, ""
}

// running gives the kind of the job of a vendor, or "".
func (in *Installer) running(vendor string) string {
	in.mu.Lock()
	defer in.mu.Unlock()
	if j := in.jobs[vendor]; j != nil {
		return j.kind
	}
	return ""
}

// versions gives the version folders of a vendor, lowest first.
func (in *Installer) versions(vendor string) []string {
	entries, _ := os.ReadDir(filepath.Join(in.o.Root, vendor)) // no folder: no copy
	var names []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") && parseVersion(e.Name()) != nil {
			names = append(names, e.Name())
		}
	}
	slices.SortFunc(names, func(a, b string) int { return parseVersion(a).compare(parseVersion(b)) })
	return names
}

// own gives the binary in the highest version folder, or "".
func (in *Installer) own(vendor, binaryName string) string {
	for _, v := range slices.Backward(in.versions(vendor)) {
		if p := filepath.Join(in.o.Root, vendor, v, binaryName); executable(p) {
			return p
		}
	}
	return ""
}

// remove deletes the OverSire copies. It gives the highest removed version.
func (in *Installer) remove(vendor string) (version, error) {
	dir := filepath.Join(in.o.Root, vendor)
	var top version
	for _, name := range in.versions(vendor) {
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return nil, err
		}
		top = parseVersion(name)
	}
	in.clearTemp(dir)
	os.Remove(dir) // fails when the app has a folder in it
	return top, nil
}

func (in *Installer) clearTemp(dir string) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// offer is the release that an install takes.
type offer struct {
	version                      version
	url, sha256, archive, source string // source is trebi-catalog or github-release
}

func (in *Installer) platform() string { return in.o.GOOS + "/" + in.o.GOARCH }

// offer finds the newest release. It makes no download of the archive.
func (in *Installer) offer(ctx context.Context, cli *provider.VendorCLI) (offer, error) {
	var best offer
	var source string
	var err error
	if cli.Release.TrebiEntry != "" {
		source = "The Trebi catalog"
		best, err = in.catalogOffer(ctx, cli)
	} else {
		source = cli.Release.GitHubRepo
		best, err = in.githubOffer(ctx, cli)
	}
	floor := parseVersion(cli.MinVersion)
	switch {
	case err != nil:
		return offer{}, err
	case best.version != nil && floor != nil && best.version.compare(floor) < 0:
		return offer{}, fmt.Errorf("The newest %s is %s. OverSire needs %s or newer.", cli.Binary, best.version, floor)
	case best.url == "":
		return offer{}, fmt.Errorf("%s has no %s for %s.", source, cli.Binary, in.platform())
	}
	return best, nil
}

// catalogOffer gives the newest version that is not yanked and has a binary for this platform.
// It checks the signature before it reads the index.
func (in *Installer) catalogOffer(ctx context.Context, cli *provider.VendorCLI) (offer, error) {
	index, err := in.get(ctx, catalogIndex, maxIndex, "")
	if err != nil {
		return offer{}, err
	}
	sigText, err := in.get(ctx, catalogIndex+".sig", maxSignature, "")
	if err != nil {
		return offer{}, err
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigText)))
	if err != nil || !ed25519.Verify(in.o.CatalogKey, index, sig) {
		return offer{}, errors.New("The signature of the Trebi catalog is not valid. OverSire installs nothing.")
	}
	var doc struct {
		Entries []struct {
			Name     string `json:"name"`
			Versions []struct {
				Version  string `json:"version"`
				Yanked   bool   `json:"yanked"`
				Binaries []struct {
					Platform string `json:"platform"`
					URL      string `json:"url"`
					Digest   string `json:"digest"`
				} `json:"binaries"`
			} `json:"versions"`
		} `json:"entries"`
	}
	var best offer
	if json.Unmarshal(index, &doc) != nil {
		return best, nil
	}
	for _, e := range doc.Entries {
		if e.Name != cli.Release.TrebiEntry {
			continue
		}
		for _, v := range e.Versions {
			ver := parseVersion(v.Version)
			if v.Yanked || ver == nil || (best.version != nil && ver.compare(best.version) <= 0) {
				continue
			}
			for _, b := range v.Binaries {
				digest, ok := strings.CutPrefix(b.Digest, "sha256:")
				sum, err := hex.DecodeString(digest)
				if b.Platform == in.platform() && ok && err == nil && len(sum) == sha256.Size && strings.HasPrefix(b.URL, "https://") {
					best = offer{ver, b.URL, strings.ToLower(digest), path.Base(b.URL), "trebi-catalog"}
					break
				}
			}
		}
	}
	return best, nil
}

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

// asset gives the https address of an asset, or "".
func (r release) asset(name string) string {
	for _, a := range r.Assets {
		if a.Name == name && strings.HasPrefix(a.URL, "https://") {
			return a.URL
		}
	}
	return ""
}

// githubOffer gives the newest <TagPrefix><version> release that is not a draft and not a prerelease.
// releases/latest can be a different product.
func (in *Installer) githubOffer(ctx context.Context, cli *provider.VendorCLI) (offer, error) {
	r := cli.Release
	list, err := in.get(ctx, "https://api.github.com/repos/"+r.GitHubRepo+"/releases?per_page=30", maxIndex, "application/vnd.github+json")
	if err != nil {
		return offer{}, err
	}
	var releases []release
	if json.Unmarshal(list, &releases) != nil {
		return offer{}, nil
	}
	var top release
	var best offer
	var text string
	for _, rel := range releases {
		t, ok := strings.CutPrefix(rel.Tag, r.TagPrefix)
		v := parseVersion(t)
		if !rel.Draft && !rel.Prerelease && ok && !strings.Contains(t, "-") && v != nil && (best.version == nil || v.compare(best.version) > 0) {
			top, best.version, text = rel, v, t
		}
	}
	if best.version == nil {
		return best, nil
	}
	name := strings.NewReplacer("{version}", text, "{os}", in.o.GOOS, "{arch}", in.o.GOARCH).Replace(r.Asset)
	url, sums := top.asset(name), top.asset("checksums.txt")
	// An old release has no checksum read: offer refuses it for its version.
	if floor := parseVersion(cli.MinVersion); url == "" || sums == "" || (floor != nil && best.version.compare(floor) < 0) {
		return best, nil
	}
	lines, err := in.get(ctx, sums, maxChecksums, "")
	if err != nil {
		return offer{}, err
	}
	for _, line := range strings.Split(string(lines), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == name && len(f[0]) == 2*sha256.Size {
			return offer{best.version, url, strings.ToLower(f[0]), name, "github-release"}, nil
		}
	}
	return offer{}, fmt.Errorf("checksums.txt has no line for %s", name)
}

// install downloads, checks and unpacks into a temporary folder, then moves the folder in with one rename.
// It gives the path of the new binary.
func (in *Installer) install(ctx context.Context, vendor string, cli *provider.VendorCLI, o offer) (string, error) {
	dir := filepath.Join(in.o.Root, vendor)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	in.clearTemp(dir) // left from a stop of the daemon
	data, err := in.get(ctx, o.url, maxArchive, "")
	if err != nil {
		return "", err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != o.sha256 {
		return "", fmt.Errorf("The SHA-256 of %s does not match. OverSire installs nothing.", o.archive)
	}
	body, err := update.Extract(data, cli.Binary, false)
	if err != nil {
		return "", errors.New("OverSire cannot unpack the archive: " + strings.TrimPrefix(err.Error(), "update: "))
	}
	staging, err := os.MkdirTemp(dir, tempPrefix+"staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging) // nothing to remove after the rename
	bin := filepath.Join(staging, cli.Binary)
	if err := os.WriteFile(bin, body, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		return "", err
	}
	switch got := in.probes.version(ctx, bin, cli); {
	case got == nil:
		return "", fmt.Errorf("%s in the archive gives no version, not %s. OverSire installs nothing.", cli.Binary, o.version)
	case got.compare(o.version) != 0:
		return "", fmt.Errorf("The archive holds %s %s, not %s. OverSire installs nothing.", cli.Binary, got, o.version)
	}
	final := filepath.Join(dir, o.version.String())
	if _, err := os.Stat(final); err == nil {
		if err := os.Rename(final, filepath.Join(dir, tempPrefix+"old-"+wire.RandomHex(8))); err != nil {
			return "", err
		}
	}
	if err := os.Rename(staging, final); err != nil {
		return "", err
	}
	for _, name := range in.versions(vendor) {
		if name != o.version.String() {
			os.RemoveAll(filepath.Join(dir, name))
		}
	}
	in.clearTemp(dir)
	return filepath.Join(final, cli.Binary), nil
}

func (in *Installer) get(ctx context.Context, url string, limit int, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", in.o.UserAgent)
	req.Header.Set("Cache-Control", "no-cache") // a cached index hides a new release
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	host := req.URL.Hostname()
	res, err := in.o.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch {
	case host == "api.github.com" && (res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusTooManyRequests):
		return nil, errors.New("GitHub allows 60 calls in one hour without a login. Try again later.")
	case res.StatusCode < 200 || res.StatusCode > 299:
		return nil, fmt.Errorf("%s returned %d.", host, res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("The answer of %s is larger than %d KiB. OverSire installs nothing.", host, limit>>10)
	}
	return data, nil
}
