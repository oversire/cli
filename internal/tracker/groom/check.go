// Package groom writes the lines of a Groom review to the tracker, and undoes them (OVERSIRE-1286). It also holds the
// check before a Groom and the event rows of the changes that a skill applied.
package groom

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/oversire/cli/internal/session"
)

var projectPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// NormalProject gives the project identifier in upper case.
func NormalProject(p string) (string, error) {
	n := strings.ToUpper(strings.TrimSpace(p))
	if !projectPattern.MatchString(n) || len(n) > 50 {
		return "", fmt.Errorf("%q is not a project identifier (for example OVERSIRE)", p)
	}
	return n, nil
}

// groomKey is the start key of the Groom of a project (StartKey.groom in the app).
func groomKey(project string) string { return "groom:" + project }

// GroomCheck tells if a Groom of the project runs, and which items have a live session.
type GroomCheck struct {
	Project string
	Key     string
	Daemon  bool                               // false: no daemon answered, the check did not run
	Holder  *session.DaemonSession             // the live session with the key; nil: the key is free
	Busy    map[string][]session.DaemonSession // item key -> live sessions, only items of the project
}

// CheckGroom reads the sessions of the daemon. The session of the caller does not hold the key.
func CheckGroom(ctx context.Context, d session.SessionLister, project, self string) (GroomCheck, error) {
	g := GroomCheck{Project: project, Key: groomKey(project), Busy: map[string][]session.DaemonSession{}}
	list, err := d.Sessions(ctx)
	if errors.Is(err, session.ErrNoDaemon) {
		return g, nil
	}
	if err != nil {
		return g, err
	}
	g.Daemon = true
	for i, s := range list {
		if !session.Live(s) {
			continue
		}
		if s.Key == g.Key && g.Holder == nil && (self == "" || s.HarnessSession != self) {
			g.Holder = &list[i]
			continue
		}
		item, ok := session.ItemOf(s)
		_, notKey := session.NormalKey(item)
		if ok && (strings.HasPrefix(item, project+"-") || strings.HasPrefix(s.Key, "enhance:") && notKey != nil) {
			g.Busy[item] = append(g.Busy[item], s)
		}
	}
	return g, nil
}
