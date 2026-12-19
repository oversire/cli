package artifact

import (
	"net/url"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// ShareScope is one scope of a share link: what the daemon answers about it in the Share
// popover, and the link of a token in that scope. A scope that is off tells its reason and
// makes no link.
type ShareScope interface {
	Info() wire.ArtifactShareScopeInfo
	URL(token string) (string, error)
}

// tailnetScope is the scope of the tailnet of this Mac: the link opens on each device of the
// Tailscale network. It is off, with the reason, when the daemon has no tailnet base.
type tailnetScope struct{ web func() string }

func (s tailnetScope) Info() wire.ArtifactShareScopeInfo {
	info := wire.ArtifactShareScopeInfo{
		Scope: wire.ArtifactShareScopeTailnet, Label: "Tailnet link",
		Detail: "Opens on each device of your Tailscale network", Available: true,
	}
	if loopbackBase(s.web()) {
		info.Available, info.Reason = false, "Tailscale is off on this Mac"
	}
	return info
}

func (s tailnetScope) URL(token string) (string, error) {
	if loopbackBase(s.web()) {
		return "", server.Refuse(server.Unavailable, "Tailscale is off on this Mac.")
	}
	return s.web() + "/share/" + token, nil
}

// offScope is a scope that the daemon cannot make now: it tells its reason and refuses a link.
type offScope struct{ info wire.ArtifactShareScopeInfo }

func (s offScope) Info() wire.ArtifactShareScopeInfo { return s.info }

func (s offScope) URL(string) (string, error) {
	return "", server.Refuse(server.Unavailable, "%s", s.info.Reason)
}

// scopes gives the scopes of a share, in the order of the Share popover: the tailnet, then the
// public link. A public scope of the cloud replaces the off scope with an adapter that asks
// the hub; no other code changes.
func (s *Service) scopes() []ShareScope {
	return []ShareScope{
		tailnetScope{web: s.web},
		offScope{info: wire.ArtifactShareScopeInfo{Scope: wire.ArtifactShareScopePublic, Label: "Public link", Available: false, Reason: "Needs OverSire Cloud"}},
	}
}

// scopeInfos gives the info of each scope, for the config of the host page and the answers of
// the daemon.
func (s *Service) scopeInfos() []wire.ArtifactShareScopeInfo {
	out := make([]wire.ArtifactShareScopeInfo, 0, 2)
	for _, sc := range s.scopes() {
		out = append(out, sc.Info())
	}
	return out
}

// hostScopes gives the scopes in the type of the host page config of the library.
func (s *Service) hostScopes() []artifacts.ShareScope {
	out := make([]artifacts.ShareScope, 0, 2)
	for _, info := range s.scopeInfos() {
		out = append(out, artifacts.ShareScope{Scope: string(info.Scope), Label: info.Label, Detail: info.Detail, Available: info.Available, Reason: info.Reason})
	}
	return out
}

// loopbackBase tells if a web base is a loopback origin, which means that Tailscale is off on
// this Mac and no other device can open the link.
func loopbackBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}
