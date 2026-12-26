package artifact

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/wire"
)

// An artifact lives on the machine of its agent. The home reads and writes the artifacts of each member.

// Group gives the members of the group and calls them (group.Store).
type Group interface {
	Self() wire.GroupMember
	// MemberEndpoint gives the address of a member from the roster, and the credential of this daemon.
	MemberEndpoint(machine string) (base, token string, ok bool)
	Members() []wire.GroupMember
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

const (
	listLimit    = 5 * time.Second  // the rows of one member
	forwardLimit = 30 * time.Second // one forwarded call
)

// ListAll adds the rows of each member to page, which holds the rows of this machine. query is the
// query of the list call, so each member applies the same filters. Only the home lists the members:
// a member gives page as it is.
func (s *Service) ListAll(ctx context.Context, page wire.ArtifactsPage, query url.Values, limit int) wire.ArtifactsPage {
	if home := s.home(); s.group == nil || (home != "" && home != s.machine) {
		return page
	}
	query.Del("all")
	path := "/v1/artifacts"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	members := slices.DeleteFunc(s.group.Members(), func(m wire.GroupMember) bool { return m.Machine == s.machine })
	rows := make([][]wire.ArtifactRow, len(members))
	page.Machines = make([]wire.ArtifactsMachine, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, listLimit)
			defer cancel()
			var theirs wire.ArtifactsPage
			err := s.group.Call(ctx, m.Machine, "GET", path, nil, &theirs)
			page.Machines[i] = wire.ArtifactsMachine{Machine: m.Machine}
			switch {
			case errors.Is(err, fleet.ErrDown):
				page.Machines[i].Error = m.Machine + " does not answer."
			case err != nil:
				page.Machines[i].Error = err.Error()
			}
			rows[i] = theirs.Artifacts
		})
	}
	wg.Wait()
	page.Machines = append([]wire.ArtifactsMachine{{Machine: s.machine}}, page.Machines...)
	page.Artifacts = append(page.Artifacts, slices.Concat(rows...)...)
	slices.SortFunc(page.Artifacts, func(a, b wire.ArtifactRow) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	if limit > 0 && len(page.Artifacts) > limit {
		page.Artifacts = page.Artifacts[:limit]
	}
	return page
}
