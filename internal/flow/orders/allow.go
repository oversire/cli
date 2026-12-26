package orders

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/oversire/cli/internal/session"
)

// allowList is the content of allow.json: the local list of what an order with no trusted caller can do.
type allowList struct {
	Runtimes []string `json:"runtimes"`
	Repos    []string `json:"repos"`
	Agents   []string `json:"agents"`
	// Environments is deprecated. The daemon talks only to the runtimes of its own machine and ignores it.
	Environments []string `json:"environments,omitempty"`
}

// Check gives an error that tells why the list refuses o, else nil.
func (l allowList) Check(o WorkOrder) error {
	if !slices.Contains(l.Runtimes, o.Runtime) {
		return fmt.Errorf("The allow list does not have the runtime %s.", o.Runtime) //nolint:staticcheck // a person reads the text
	}
	switch p := o.Payload.(type) {
	case session.LaunchRequest:
		if !slices.Contains(l.Agents, p.Agent) {
			return fmt.Errorf("The allow list does not have the agent %s.", p.Agent) //nolint:staticcheck // a person reads the text
		}
		if !l.hasRepo(p.Repo) {
			return fmt.Errorf("The allow list has no repo %s.", p.Repo) //nolint:staticcheck // a person reads the text
		}
		return nil
	case session.StopPayload, session.ReadPayload, session.SendPayload, session.HistoryPayload:
		return nil
	}
	return fmt.Errorf("The allow list does not know this order.") //nolint:staticcheck // a person reads the text
}

// hasRepo matches the exact path or a listed parent folder. A remote URL must match exactly.
func (l allowList) hasRepo(repo string) bool {
	if slices.Contains(l.Repos, repo) {
		return true
	}
	if !filepath.IsAbs(repo) {
		return false
	}
	repo = filepath.Clean(repo)
	for _, r := range l.Repos {
		if !filepath.IsAbs(r) {
			continue
		}
		rel, err := filepath.Rel(filepath.Clean(r), repo)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// Summary is the part of the list that the hub shows.
func (l allowList) Summary() AllowSummary {
	return AllowSummary{Runtimes: nonNil(l.Runtimes), Repos: len(l.Repos), Agents: nonNil(l.Agents)}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// AllowFile reads allow.json again for each check, so an edit applies without a restart.
type AllowFile struct{ Path string }

var environmentsWarning sync.Once //nolint:gochecknoglobals // one warning in each process

func (f AllowFile) load() (allowList, error) {
	var l allowList
	b, err := os.ReadFile(f.Path)
	if errors.Is(err, os.ErrNotExist) {
		return l, fmt.Errorf("The allow list %s does not exist. Make it to allow orders.", f.Path) //nolint:staticcheck // a person reads the text
	}
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("The allow list %s is not valid JSON: %v", f.Path, err) //nolint:staticcheck // a person reads the text
	}
	if len(l.Environments) > 0 {
		environmentsWarning.Do(func() {
			slog.Warn("allow list: environments is ignored, the daemon runs sessions only on this machine; remove it", "path", f.Path)
		})
	}
	return l, nil
}

func (f AllowFile) Check(o WorkOrder) error {
	l, err := f.load()
	if err != nil {
		return err
	}
	return l.Check(o)
}

// Summary is empty when the file is missing or bad.
func (f AllowFile) Summary() AllowSummary {
	l, _ := f.load() // a bad file gives an empty summary
	return l.Summary()
}
