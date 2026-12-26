package projecticon

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/provider"
)

const (
	maxDownload = 2 << 20
	timeout     = 30 * time.Second
	syncEvery   = time.Hour
)

type kind string

const (
	uploadSource kind = "upload"
	emojiSource  kind = "emoji"
	imageSource  kind = "image" // a URL of the tracker
	repoSource   kind = "repo"  // owner/repo: a logo file in the repo
	orgSource    kind = "org"   // the avatar of an org or a user
	letterSource kind = "letter"
)

// The logo files of a repo. SVG files can hold script, so they are not read.
var repoFiles = []string{"logo.png", ".github/logo.png"}

var errPrivate = errors.New("the image is not at a public address")

// source is one place that an icon can come from. value is the key, the emoji, the URL or the repo.
type source struct {
	kind  kind
	value string
}

// name is the name of the cached PNG of a remote source.
func (s source) name() string {
	switch s.kind {
	case imageSource:
		sum := sha256.Sum256([]byte(s.value))
		return fmt.Sprintf("image-%x", sum[:8])
	case repoSource:
		return "repo-" + strings.ReplaceAll(s.value, "/", "~")
	case orgSource:
		return "org-" + s.value
	}
	return ""
}

func (b *Book) path(s source) string {
	if s.kind == uploadSource {
		return b.uploadPath(s.value)
	}
	return b.cachePath(s.name())
}

// linked gives the sources of the GitHub links of a project. The orgs end with the owners of the repos.
func linked(links []string) (repos, orgs []source) {
	var owners []source
	for _, link := range links {
		if g, ok := settings.NormalLink(link); !ok {
			continue
		} else if owner, _, found := strings.Cut(g, "/"); found {
			repos = append(repos, source{repoSource, g})
			owners = append(owners, source{orgSource, owner})
		} else {
			orgs = append(orgs, source{orgSource, g})
		}
	}
	return repos, append(orgs, owners...)
}

// sources gives the sources of the choice of a project, best first. The letter is last.
func (b *Book) sources(key string, p provider.Project, local settings.ProjectSettings) []source {
	var tracker []source
	if l := p.Logo; l != nil && l.Value != "" {
		switch l.Kind {
		case "emoji":
			tracker = []source{{emojiSource, l.Value}}
		case "image":
			tracker = []source{{imageSource, l.Value}}
		}
	}
	repos, orgs := linked(local.GitHub)
	upload := source{uploadSource, key}
	var out []source
	choice, value, _ := strings.Cut(local.Icon, ":")
	switch choice {
	case "upload":
		out = []source{upload}
	case "tracker":
		out = tracker
	case "repo":
		if g, ok := settings.NormalLink(value); ok && strings.Contains(g, "/") {
			owner, _, _ := strings.Cut(g, "/")
			out = []source{{repoSource, g}, {orgSource, owner}}
		}
	case "org":
		if g, ok := settings.NormalLink(value); ok && !strings.Contains(g, "/") {
			out = []source{{orgSource, g}}
		}
	case "letter":
	default:
		if _, err := os.Stat(b.uploadPath(key)); err == nil {
			out = []source{upload}
		}
		out = append(append(append(out, tracker...), repos[:min(1, len(repos))]...), orgs...)
	}
	seen := map[source]bool{}
	out = slices.DeleteFunc(out, func(s source) bool {
		had := seen[s]
		seen[s] = true
		return had
	})
	return append(out, source{letterSource, ""})
}

// current gives the first source that has an image now.
func (b *Book) current(key string, p provider.Project, local settings.ProjectSettings) source {
	for _, s := range b.sources(key, p, local) {
		if s.kind == emojiSource || s.kind == letterSource {
			return s
		}
		if _, err := os.Stat(b.path(s)); err == nil {
			return s
		}
	}
	return source{letterSource, ""}
}

// Kick makes Run fetch the images that are due now. It does not block.
func (b *Book) Kick() {
	select {
	case b.kick <- struct{}{}:
	default:
	}
}

// Run fetches the remote images each hour and after a Kick. It returns after ctx ends.
func (b *Book) Run(ctx context.Context) error {
	t := time.NewTicker(syncEvery)
	defer t.Stop()
	for {
		b.Sync(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-b.kick:
		}
	}
}

// Sync gets the remote sources of each project, best first, until one has an image. It gets a source at most one
// time each day.
func (b *Book) Sync(ctx context.Context) {
	s := b.o.Settings()
	changed, fetched := false, false
	for _, p := range b.o.Projects() {
		key := strings.ToUpper(p.Identifier)
		if !keyRE.MatchString(key) || ctx.Err() != nil {
			continue
		}
		b.allow(b.o.Hosts(p.Ref))
		got, tried := b.syncProject(ctx, key, b.sources(key, p, s.Project(key)))
		changed, fetched = changed || got, fetched || tried
	}
	if fetched {
		b.mu.Lock()
		err := config.WriteJSON(b.index(), b.tried)
		b.mu.Unlock()
		if err != nil {
			b.o.Log.Warn("project icons: keep the index", "err", err)
		}
	}
	if changed {
		b.o.Changed()
	}
}

// syncProject gets the remote sources of one project until one has an image. changed tells that it got an image,
// fetched that it tried to get one.
func (b *Book) syncProject(ctx context.Context, key string, sources []source) (changed, fetched bool) {
	for _, src := range sources {
		if src.kind == uploadSource {
			if _, err := os.Stat(b.uploadPath(key)); err == nil {
				break
			}
			continue
		}
		if src.kind == emojiSource || src.kind == letterSource {
			break
		}
		name := src.name()
		_, missing := os.Stat(b.cachePath(name))
		b.mu.Lock()
		due := time.Since(b.tried[name]) >= maxAge
		if due {
			b.tried[name] = time.Now()
		}
		b.mu.Unlock()
		if !due {
			if missing == nil {
				break
			}
			continue
		}
		fetched = true
		if err := b.fetch(ctx, src); err != nil {
			b.o.Log.Debug("project icon", "project", key, "kind", string(src.kind), "err", err)
			if missing == nil {
				break // the old image stays
			}
			continue
		}
		return true, true
	}
	return false, fetched
}

// fetch gets one remote image and keeps it when it changed.
func (b *Book) fetch(ctx context.Context, s source) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var raw []byte
	var err error
	switch s.kind {
	case imageSource:
		raw, err = b.download(ctx, s.value)
	case orgSource:
		var user struct {
			Avatar string `json:"avatar_url"`
		}
		if err = b.api(ctx, "users/"+s.value, &user); err == nil {
			u, perr := url.Parse(user.Avatar)
			if perr != nil {
				return perr
			}
			q := u.Query()
			q.Set("s", "128")
			u.RawQuery = q.Encode()
			raw, err = b.download(ctx, u.String())
		}
	case repoSource:
		for _, file := range repoFiles {
			var content struct {
				Content  string `json:"content"`
				Encoding string `json:"encoding"`
			}
			if err = b.api(ctx, "repos/"+s.value+"/contents/"+file, &content); err == nil && content.Encoding == "base64" {
				raw, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(content.Content, "\n", ""))
				break
			}
		}
	}
	if err != nil {
		return err
	}
	out, err := decode(raw, maxRemoteSide)
	if err != nil {
		return err
	}
	return config.WriteFile(b.cachePath(s.name()), out, 0o600)
}

func (b *Book) api(ctx context.Context, path string, out any) error {
	stdout, _, err := b.o.GitHub.Run(ctx, "gh", []string{"api", path}, nil)
	if err != nil {
		return fmt.Errorf("gh api %s: %w", path, err)
	}
	return json.Unmarshal(stdout, out)
}

// download gets an HTTPS URL with no credential.
func (b *Book) download(ctx context.Context, address string) ([]byte, error) {
	if !strings.HasPrefix(address, "https://") {
		return nil, errors.New("the image address is not HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: b.o.Transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || len(via) > 5 {
			return errors.New("the redirect of the image is refused")
		}
		return nil
	}}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the image answered %s", res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxDownload+1))
	if err == nil && len(raw) > maxDownload {
		err = errImage
	}
	return raw, err
}

// allow lets the downloads reach the hosts of a tracker, also at a private address.
func (b *Book) allow(hosts []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range hosts {
		b.allowed[strings.ToLower(h)] = true
	}
}

// sharedNet is the address range of carrier NAT and of Tailscale.
var sharedNet = netip.MustParsePrefix("100.64.0.0/10")

// transport checks each address that it dials, so a name that resolves to a private address does not pass. It uses
// no proxy, because a proxy resolves the name itself.
func (b *Book) transport() *http.Transport {
	public := func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return errPrivate
		}
		if a := ap.Addr().Unmap(); !a.IsGlobalUnicast() || a.IsPrivate() || sharedNet.Contains(a) {
			return errPrivate
		}
		return nil
	}
	return &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		d := net.Dialer{Timeout: timeout}
		b.mu.Lock()
		trusted := b.allowed[strings.ToLower(host)]
		b.mu.Unlock()
		if !trusted {
			d.Control = public
		}
		return d.DialContext(ctx, network, address)
	}}
}
