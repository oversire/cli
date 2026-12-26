package icon

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/settings"
	trackersource "github.com/oversire/cli/internal/tracker/source"
)

const (
	timeout   = 30 * time.Second
	syncEvery = time.Hour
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
func (b *Book) sources(key string, p trackersource.Project, local settings.ProjectSettings) []source {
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
func (b *Book) current(key string, p trackersource.Project, local settings.ProjectSettings) source {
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
		got, tried := b.syncProject(ctx, key, b.o.Hosts(p.Ref), b.sources(key, p, s.Project(key)))
		changed, fetched = changed || got, fetched || tried
	}
	if fetched {
		b.mu.Lock()
		err := config.WriteJSON(b.index(), b.tried)
		b.mu.Unlock()
		if err != nil {
			b.o.Log.WarnContext(ctx, "project icons: keep the index", "err", err)
		}
	}
	if changed {
		b.o.Changed()
	}
}

// syncProject gets the remote sources of one project until one has an image. changed tells that it got an image,
// fetched that it tried to get one.
func (b *Book) syncProject(ctx context.Context, key string, hosts []string, sources []source) (changed, fetched bool) {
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
		if err := b.fetch(ctx, src, hosts); err != nil {
			b.o.Log.DebugContext(ctx, "project icon", "project", key, "kind", string(src.kind), "err", err)
			if missing == nil {
				break // the old image stays
			}
			continue
		}
		return true, true
	}
	return false, fetched
}

// fetch gets one remote image and keeps it when it changed. An image of the tracker can be on its hosts.
func (b *Book) fetch(ctx context.Context, s source, hosts []string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var raw []byte
	var err error
	switch s.kind {
	case imageSource:
		raw, err = b.o.Fetcher.Fetch(ctx, s.value, hosts)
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
			raw, err = b.o.Fetcher.Fetch(ctx, u.String(), nil)
		}
	case repoSource:
		// The logo files of a repo. SVG files can hold script, so they are not read.
		for _, file := range []string{"logo.png", ".github/logo.png"} {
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
