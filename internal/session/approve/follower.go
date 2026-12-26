package approve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
)

// PullEvery is the time between two copies of the settings of home.
const PullEvery = 30 * time.Second

// HomeFinder is the group (fleet.Roster). It gives the mirror home, also for a group with a cloud.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
}

// Follower copies the settings of home into the local file of a member daemon.
type Follower struct {
	home   HomeFinder
	remote fleet.Remote
	store  *Store
	every  time.Duration
	log    *slog.Logger
	down   bool // the last pull failed and the log has the error
}

// NewFollower makes the follower. remote sends the calls of a member to home, with a time limit, and it gives the
// bytes of the answer for a *[]byte.
func NewFollower(home HomeFinder, store *Store, remote fleet.Remote, log *slog.Logger) *Follower {
	if log == nil {
		log = slog.Default()
	}
	return &Follower{home: home, remote: remote, store: store, every: PullEvery, log: log}
}

// Run pulls at the start and each PullEvery. A failed pull keeps the last copy.
func (f *Follower) Run(ctx context.Context) error {
	t := time.NewTicker(f.every)
	defer t.Stop()
	for {
		f.tick(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (f *Follower) tick(ctx context.Context) {
	err := f.Pull(ctx)
	switch {
	case err != nil && !f.down:
		f.log.WarnContext(ctx, "approvals: cannot copy the settings of home; the last copy stays", "err", err)
		f.down = true
	case err == nil && f.down:
		f.log.InfoContext(ctx, "approvals: copy of the settings works again")
		f.down = false
	}
}

// Pull copies the settings of home once. It does nothing on the home daemon.
func (f *Follower) Pull(ctx context.Context) error {
	base, token, self := f.home.MirrorHome()
	if self {
		return nil
	}
	body, err := f.fetch(ctx, base+"/v1/approvals/settings", token)
	if err != nil {
		return err
	}
	var s session.ApprovalSettings
	if err := json.Unmarshal(body, &s); err != nil {
		return fmt.Errorf("the settings of home are not valid: %w", err)
	}
	changed, err := f.store.Copy(s)
	if err != nil {
		return err
	}
	if changed {
		f.log.InfoContext(ctx, "approvals: copied the settings of home", "revision", s.Revision)
	}
	return nil
}

// fetch gets the bytes of the answer of home. A cut answer gives its bytes, so the JSON check refuses it.
func (f *Follower) fetch(ctx context.Context, address, token string) ([]byte, error) {
	var body []byte
	err := f.remote.Do(ctx, "GET", address, token, nil, &body)
	var refused *fleet.RemoteError
	var noAnswer *url.Error
	switch {
	case errors.As(err, &refused):
		return nil, fmt.Errorf("home answered %s", refused.Status)
	case errors.Is(err, fleet.ErrDown) && errors.As(err, &noAnswer):
		return nil, noAnswer // the log keeps the text of the HTTP client
	case err != nil && !errors.Is(err, fleet.ErrBadAnswer):
		return nil, err
	}
	return body, nil
}
