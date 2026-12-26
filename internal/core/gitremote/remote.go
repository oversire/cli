// Package gitremote reads git remote URLs.
package gitremote

import (
	"net/url"
	"regexp"
	"strings"
)

var scpRemote = regexp.MustCompile(`^(?:[^@/\s]+@)?[^/:\s]+:(.+)$`)

// ParseRemote gives owner/name from a git remote URL. A GitLab subgroup path stays whole.
func ParseRemote(remote string) (string, bool) {
	remote = strings.TrimSpace(remote)
	var path string
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil || u.Host == "" || u.Scheme == "file" {
			return "", false
		}
		path = u.Path
	} else if m := scpRemote.FindStringSubmatch(remote); m != nil {
		path = m[1]
	} else {
		return "", false
	}
	path = strings.Trim(strings.TrimSuffix(strings.Trim(path, "/"), ".git"), "/")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return "", false
	}
	for _, p := range parts {
		if p == "" {
			return "", false
		}
	}
	return path, true
}

// Host gives the host of a remote URL or scp form, for example github.com. It gives "" when the remote has no host.
func Host(remote string) string {
	remote = strings.TrimSpace(remote)
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil || u.Scheme == "file" {
			return ""
		}
		return u.Hostname()
	}
	if m := scpHost.FindStringSubmatch(remote); m != nil {
		return m[1]
	}
	return ""
}

var scpHost = regexp.MustCompile(`^(?:[^@/\s]+@)?([^/:\s]+):.+$`)
