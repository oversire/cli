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
)

// An artifact lives on the machine of its agent. The home reads and writes the artifacts of each member.

// Group gives the members of the group and calls them (fleet.Roster).
type Group interface {
	Self() fleet.GroupMember
	// MemberEndpoint gives the address of a member from the roster, and the credential of this daemon.
	MemberEndpoint(machine string) (base, token string, ok bool)
	Members() []fleet.GroupMember
	Call(ctx context.Context, machine, method, path string, body, out any) error
}

// listLimit is the time that one member has for its rows.
const listLimit = 5 * time.Second

// ListAll adds the rows of each member to page, which holds the rows of this machine. query is the
// query of the list call, so each member applies the same filters. Only the home lists the members:
// a member gives page as it is.
func (s *Service) ListAll(ctx context.Context, page ArtifactsPage, query url.Values, limit int) ArtifactsPage {
	if home := s.home(); s.group == nil || (home != "" && home != s.machine) {
		return page
	}
	query.Del("all")
	path := "/v1/artifacts"
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	members := slices.DeleteFunc(s.group.Members(), func(m fleet.GroupMember) bool { return m.Machine == s.machine })
	rows := make([][]ArtifactRow, len(members))
	page.Machines = make([]ArtifactsMachine, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, listLimit)
			defer cancel()
			var theirs ArtifactsPage
			err := s.group.Call(ctx, m.Machine, "GET", path, nil, &theirs)
			page.Machines[i] = ArtifactsMachine{Machine: m.Machine}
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
	page.Machines = append([]ArtifactsMachine{{Machine: s.machine}}, page.Machines...)
	page.Artifacts = append(page.Artifacts, slices.Concat(rows...)...)
	slices.SortFunc(page.Artifacts, func(a, b ArtifactRow) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	if limit > 0 && len(page.Artifacts) > limit {
		page.Artifacts = page.Artifacts[:limit]
	}
	return page
}
