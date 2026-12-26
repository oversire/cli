package approve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/wire"
)

// PullEvery is the time between two copies of the settings of home.
const PullEvery = 30 * time.Second

// HomeFinder is the group (group.Store). It gives the same home as ci.Forward, also for a group with a cloud.
type HomeFinder interface {
	MirrorHome() (base, token string, self bool)
}

// Follower copies the settings of home into the local file of a member daemon.
type Follower struct {
	home   HomeFinder
	client *http.Client
	store  *Store
	every  time.Duration
	log    *slog.Logger
	down   bool // the last pull failed and the log has the error
}

// NewFollower makes the follower. A nil client gets a client with a 10 s limit.
func NewFollower(home HomeFinder, store *Store, client *http.Client, log *slog.Logger) *Follower {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	if log == nil {
		log = slog.Default()
	}
	return &Follower{home: home, client: client, store: store, every: PullEvery, log: log}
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
		f.log.Warn("approvals: cannot copy the settings of home; the last copy stays", "err", err)
		f.down = true
	case err == nil && f.down:
		f.log.Info("approvals: copy of the settings works again")
		f.down = false
	}
}

// Pull copies the settings of home once. It does nothing on the home daemon.
func (f *Follower) Pull(ctx context.Context) error {
	base, token, self := f.home.MirrorHome()
	if self {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/approvals/settings", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(app.ForwardedHeader, "1")
	resp, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("home answered %s", resp.Status)
	}
	var s wire.ApprovalSettings
	if err := json.Unmarshal(body, &s); err != nil {
		return fmt.Errorf("the settings of home are not valid: %w", err)
	}
	changed, err := f.store.Copy(s)
	if err != nil {
		return err
	}
	if changed {
		f.log.Info("approvals: copied the settings of home", "revision", s.Revision)
	}
	return nil
}
