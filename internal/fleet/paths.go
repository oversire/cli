// The links that open a page of the app on the Mac of the click (contract link.json).
// GET /go/<route> finds the Mac of the click from the remote address and pushes an openRoute frame to its app.

package fleet

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// LinkPath is a route of the app plus a row to show.
type LinkPath struct {
	Route string
	Focus string
}

var ErrBadRoute = errors.New("This is not an OverSire link.") //nolint:staticcheck // a person reads the text

// routeHeads is the RouteHead enum of contract/schema/link.json.
func routeHeads() []string {
	return []string{"home", "inbox", "intake", "activity", "work", "mine", "sessions", "agents", "queue", "plan", "runs", "run",
		"prs", "insights", "settings", "project", "item", "epic", "artifacts", "pr", "session", "needs", "groom", "snap"}
}

var (
	segment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._:-]{0,99}$`) // session ids have ":", and a repository can be "_"
	keyArg  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*-[0-9]+$`)
)

const maxRoute = 256

// ParseLinkPath checks a route and a focus. It refuses a scheme, a host, "..", an empty segment and an unknown head,
// so that a page cannot send the browser to another place.
func ParseLinkPath(route, focus string) (LinkPath, error) {
	route = strings.TrimPrefix(route, "/")
	if route == "" || len(route) > maxRoute {
		return LinkPath{}, ErrBadRoute
	}
	parts := strings.Split(route, "/")
	if len(parts) > 5 || !slices.Contains(routeHeads(), strings.ToLower(parts[0])) {
		return LinkPath{}, ErrBadRoute
	}
	for _, p := range parts[1:] {
		if !segment.MatchString(p) || strings.Contains(p, "..") {
			return LinkPath{}, ErrBadRoute
		}
	}
	if focus != "" && (!segment.MatchString(focus) || focus[0] == '_' || strings.Contains(focus, ":")) {
		return LinkPath{}, ErrBadRoute
	}
	return LinkPath{Route: route, Focus: focus}, nil
}

// ParseLinkArg reads the argument of `oversire open`: an item key, a route, an oversire:// link or a /go/ web link.
func ParseLinkArg(arg string) (LinkPath, error) {
	arg = strings.TrimSpace(arg)
	if keyArg.MatchString(arg) {
		return LinkPath{Route: "item/" + strings.ToUpper(arg)}, nil
	}
	if !strings.Contains(arg, "://") {
		route, focus, _ := strings.Cut(arg, "#")
		return ParseLinkPath(route, focus)
	}
	u, err := url.Parse(arg)
	if err != nil {
		return LinkPath{}, ErrBadRoute
	}
	switch strings.ToLower(u.Scheme) {
	case "oversire":
		return ParseLinkPath(strings.TrimPrefix(u.Host+u.Path, "/"), u.Fragment)
	case "http", "https":
		route, ok := strings.CutPrefix(u.Path, "/go/")
		if !ok {
			return LinkPath{}, ErrBadRoute
		}
		return ParseLinkPath(route, u.Query().Get("focus"))
	}
	return LinkPath{}, ErrBadRoute
}

// App gives the oversire:// link, for example oversire://item/OVERSIRE-400/changes#OVERSIRE-402.
func (p LinkPath) App() string {
	if p.Focus == "" {
		return "oversire://" + p.Route
	}
	return "oversire://" + p.Route + "#" + p.Focus
}

// Web gives the /go/ link on the daemon at base. Empty base: empty.
func (p LinkPath) Web(base string) string {
	if base == "" {
		return ""
	}
	s := strings.TrimSuffix(base, "/") + "/go/" + p.Route
	if p.Focus != "" {
		s += "?focus=" + url.QueryEscape(p.Focus)
	}
	return s
}

// Item gives the key of an item route, else "".
func (p LinkPath) Item() string {
	parts := strings.Split(p.Route, "/")
	if len(parts) < 2 || !strings.EqualFold(parts[0], "item") {
		return ""
	}
	return strings.ToUpper(parts[1])
}

// Print writes the links. A terminal gets an OSC 8 link; web is the /go/ link, empty when the daemon has none.
func (p LinkPath) Print(w io.Writer, web string, tty bool) error {
	app := p.App()
	var err error
	if tty {
		_, err = fmt.Fprintf(w, "Open in OverSire: \x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\\n", app, app)
	} else {
		_, err = fmt.Fprintf(w, "App link: %s\n", app)
	}
	if err == nil && web != "" {
		_, err = fmt.Fprintf(w, "Web link: %s (⌘-click)\n", web)
	}
	return err
}
