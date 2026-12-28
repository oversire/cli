package builtin_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/cli/selfupdate"
	coreapp "github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/vendors"
)

// fakeGet is the download seam: it answers by the URL.
type fakeGet map[string][]byte

func (f fakeGet) get(_ context.Context, url, _ string, _ int) ([]byte, error) {
	body, ok := f[url]
	if !ok {
		return nil, errors.New("no answer for " + url)
	}
	return body, nil
}

func tarGz(t *testing.T, name, content string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	gz.Close()
	return b.Bytes()
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

const (
	planeURL     = "https://dl.test/plane.tar.gz"
	releases     = "https://api.github.com/repos/Big-Time-Data/big-timer-releases/releases?per_page=30"
	btName       = "big-timer-cli_1.0.13_linux_amd64.tar.gz"
	btURL        = "https://github.com/x/" + btName
	btSumsURL    = "https://github.com/x/checksums.txt"
	catalogIndex = "https://catalog.trebi.ai/v1/index.json"
	catalogSig   = catalogIndex + ".sig"
)

// catalog is a signed Trebi catalog with plane-cli <version>, and a newer version that is yanked.
func catalog(key ed25519.PrivateKey, version, platform, sum string) fakeGet {
	index := fmt.Appendf(nil, `{"entries":[{"name":"plane","versions":[
		{"version":"9.0.0","yanked":true,"binaries":[{"platform":%[2]q,"url":%[4]q,"digest":"sha256:%[3]s"}]},
		{"version":%[1]q,"binaries":[{"platform":%[2]q,"url":%[4]q,"digest":"sha256:%[3]s"}]}]}]}`, version, platform, sum, planeURL)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, index))
	return fakeGet{catalogIndex: index, catalogSig: []byte(sig + "\n")}
}

func btRelease(tag string, archive []byte, sums string) fakeGet {
	list := fmt.Sprintf(`[{"tag_name":"other-v9.0.0"},{"tag_name":"cli-v3.0.0","draft":true},{"tag_name":"cli-v2.0.0-rc1"},
		{"tag_name":%q,"assets":[{"name":%q,"browser_download_url":%q},{"name":"checksums.txt","browser_download_url":%q}]}]`,
		tag, btName, btURL, btSumsURL)
	return fakeGet{releases: []byte(list), btSumsURL: []byte(sums), btURL: archive}
}

func TestInstall(t *testing.T) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	_, otherKey, _ := ed25519.GenerateKey(nil)
	good := tarGz(t, "plane-cli", "0.2.3")
	bt := tarGz(t, "big-timer-cli", "1.0.13")
	goodCatalog := func() fakeGet {
		h := catalog(private, "0.2.3", "linux/amd64", digest(good))
		h[planeURL] = good
		return h
	}
	withArchive := func(body []byte) fakeGet {
		h := catalog(private, "0.2.3", "linux/amd64", digest(body))
		h[planeURL] = body
		return h
	}
	goodBT := btRelease("cli-v1.0.13", bt, digest(bt)+"  "+btName+"\n")

	for _, tc := range []struct {
		name    string
		vendor  string
		http    fakeGet
		own     string // the version of the OverSire copy before the call
		remove  bool
		status  coreapp.AppCallStatus
		summary string // with {root}
		action  string // of the data and of the row; "": no row
		keeps   string // the version of the OverSire copy after the call
	}{
		{name: "a good install", http: goodCatalog(), summary: "Installed plane-cli 0.2.3 in {root}/plane/0.2.3.", action: "installed", keeps: "0.2.3"},
		{name: "an update", http: goodCatalog(), own: "0.2.2", summary: "Updated plane-cli from 0.2.2 to 0.2.3.", action: "updated", keeps: "0.2.3"},
		{name: "the same version", http: goodCatalog(), own: "0.2.3", summary: "plane-cli 0.2.3 is installed. It is the newest version.", keeps: "0.2.3"},
		{name: "from GitHub", vendor: "bigtimer", http: goodBT, summary: "Installed big-timer-cli 1.0.13 in {root}/bigtimer/1.0.13.", action: "installed", keeps: "1.0.13"},
		{name: "a remove", remove: true, own: "0.2.3", summary: "Removed the OverSire copy of plane-cli 0.2.3. OverSire now uses {path}/plane-cli 0.2.2.", action: "removed"},
		{name: "nothing to remove", remove: true, summary: "OverSire has no copy of plane-cli. Nothing to remove."},
		{name: "gh", vendor: "github", status: coreapp.AppCallNotAllowed,
			summary: "OverSire does not install gh. Install it with Homebrew: `brew install gh`. gh keeps its own login."},
		{name: "remove gh", vendor: "github", remove: true, status: coreapp.AppCallNotAllowed,
			summary: "OverSire does not install gh. Remove it with Homebrew: `brew uninstall gh`."},
		{name: "unknown vendor", vendor: "linear", status: coreapp.AppCallNotAllowed, summary: "OverSire has no vendor linear. Give bigtimer, github or plane."},
		{name: "signature", http: catalog(otherKey, "0.2.3", "linux/amd64", digest(good)), status: coreapp.AppCallFailed,
			summary: "The signature of the Trebi catalog is not valid. OverSire installs nothing."},
		{name: "digest", http: func() fakeGet { h := goodCatalog(); h[planeURL] = bt; return h }(), status: coreapp.AppCallFailed,
			summary: "The SHA-256 of plane.tar.gz does not match. OverSire installs nothing."},
		{name: "too old", http: catalog(private, "0.2.1", "linux/amd64", digest(good)), status: coreapp.AppCallFailed,
			summary: "The newest plane-cli is 0.2.1. OverSire needs 0.2.2 or newer."},
		{name: "no build", http: catalog(private, "0.2.3", "darwin/arm64", digest(good)), status: coreapp.AppCallFailed,
			summary: "The Trebi catalog has no plane-cli for linux/amd64."},
		{name: "no release", vendor: "bigtimer", http: btRelease("x", nil, ""), status: coreapp.AppCallFailed,
			summary: "Big-Time-Data/big-timer-releases has no big-timer-cli for linux/amd64."},
		{name: "no checksum line", vendor: "bigtimer", http: btRelease("cli-v1.0.13", bt, "x  y\n"), status: coreapp.AppCallFailed,
			summary: "checksums.txt has no line for " + btName},
		{name: "unpack", http: withArchive(tarGz(t, "other", "0.2.3")), status: coreapp.AppCallFailed,
			summary: "OverSire cannot unpack the archive: the archive has no plane-cli"},
		{name: "wrong version", http: withArchive(tarGz(t, "plane-cli", "0.2.4")), own: "0.2.2", status: coreapp.AppCallFailed,
			summary: "The archive holds plane-cli 0.2.4, not 0.2.3. OverSire installs nothing.", keeps: "0.2.2"},
		{name: "no version", http: withArchive(tarGz(t, "plane-cli", "x")), status: coreapp.AppCallFailed,
			summary: "plane-cli in the archive gives no version, not 0.2.3. OverSire installs nothing."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vendor := tc.vendor
			if vendor == "" {
				vendor = "plane"
			}
			binaryName := map[string]string{"plane": "plane-cli", "bigtimer": "big-timer-cli"}[vendor]
			w := newWorld(t, defaultRows(), defaultLinks())
			w.newCalls(vendors.NewInstaller(vendors.InstallerOptions{Get: tc.http.get, Extract: selfupdate.Extract, Run: w.run, Root: w.root, GOOS: "linux", GOARCH: "amd64",
				CatalogKey: public}))
			dir := filepath.Join(w.root, vendor)
			if tc.own != "" {
				writeBinary(t, filepath.Join(dir, tc.own, binaryName), tc.own)
			}
			// An app of release 1 uses the same folder. Its folders stay.
			writeBinary(t, filepath.Join(dir, ".staging-app", "x"), "x")
			writeBinary(t, filepath.Join(dir, ".daemon-staging-old", "x"), "x")

			action := "vendor.install"
			if tc.remove {
				action = "vendor.remove"
			}
			res := w.take(vendorCall(action, vendors.VendorActionArgs{Vendor: vendor}))
			status := tc.status
			if status == "" {
				status = coreapp.AppCallOK
			}
			want := filepath.FromSlash(strings.NewReplacer("{root}", w.root, "{path}", w.paths).Replace(tc.summary))
			if tc.status != "" {
				want = tc.summary
			}
			if res.Status != status || res.Summary != want {
				t.Fatalf("%s %q, want %q", res.Status, res.Summary, want)
			}

			var names []string
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				names = append(names, e.Name())
			}
			wantNames := []string{".staging-app"}
			if status != coreapp.AppCallOK {
				// A refusal or an error can stop before the daemon clears its old folder.
				names = slices.DeleteFunc(names, func(n string) bool { return n == ".daemon-staging-old" })
			} else if tc.action == "" {
				wantNames = []string{".daemon-staging-old", ".staging-app"}
			}
			if tc.keeps != "" {
				wantNames = append(wantNames, tc.keeps)
			}
			if !slices.Equal(names, wantNames) {
				t.Fatal("folders", names, wantNames)
			}

			rows := w.rows.all()
			if tc.action == "" {
				if len(rows) != 0 {
					t.Fatal(rows)
				}
				return
			}
			ch := data[vendors.VendorChange](t, res)
			kind, verb := vendors.KindVendorInstalled, "Installed "
			switch tc.action {
			case "removed":
				kind, verb = vendors.KindVendorRemoved, "Removed "
			case "updated":
				verb = "Updated "
			}
			catalog, err := event.LoadCatalog()
			if err != nil {
				t.Fatal(err)
			}
			if ch.Action != tc.action || len(rows) != 1 || rows[0].Kind != kind || !strings.HasPrefix(rows[0].ID, "vendor-"+tc.action+":mba:") ||
				!strings.HasPrefix(rows[0].Summary, verb+binaryName) || len(catalog.Problems(rows[0])) > 0 {
				t.Fatalf("%+v %+v", ch, rows)
			}
		})
	}
}

// A second install of a vendor gets the job that runs. A remove does not.
func TestInstallOneAtATime(t *testing.T) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	archive := tarGz(t, "plane-cli", "0.2.3")
	h := catalog(private, "0.2.3", "linux/amd64", digest(archive))
	h[planeURL] = archive
	held := &heldGet{h: h, started: make(chan struct{}, 8), hold: make(chan struct{})}
	w := newWorld(t, defaultRows(), defaultLinks())
	w.newCalls(vendors.NewInstaller(vendors.InstallerOptions{Get: held.get, Extract: selfupdate.Extract, Run: w.run, Root: w.root, GOOS: "linux", GOARCH: "amd64", CatalogKey: public}))
	install := vendorCall("vendor.install", vendors.VendorActionArgs{Vendor: "plane"})

	ctx, leave := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := install.send(ctx, w.book)
		first <- err
	}()
	<-held.started
	res := w.take(vendorCall("vendor.remove", vendors.VendorActionArgs{Vendor: "plane"}))
	if res.Status != coreapp.AppCallNotAllowed || res.Summary != "An install of plane-cli runs. Try again when it ends." {
		t.Fatal(res)
	}
	list := w.take(vendorCall("vendor.list", map[string]any{}))
	if !strings.Contains(string(list.Data), `"job":"installing"`) {
		t.Fatal(string(list.Data))
	}
	leave()
	if err := <-first; err == nil {
		t.Fatal("the caller left")
	}
	second := make(chan coreapp.AppCallResult, 1)
	go func() {
		res, _ := install.send(context.Background(), w.book)
		second <- res
	}()
	close(held.hold)
	// The second call joins the job, or finds the version that the job installed.
	if res := <-second; res.Status != coreapp.AppCallOK {
		t.Fatal(res)
	}
	if rows := w.rows.all(); len(rows) != 1 {
		t.Fatal(rows)
	}
}

type heldGet struct {
	h             fakeGet
	started, hold chan struct{}
}

func (h *heldGet) get(ctx context.Context, url, accept string, limit int) ([]byte, error) {
	h.started <- struct{}{}
	<-h.hold
	return h.h.get(ctx, url, accept, limit)
}
