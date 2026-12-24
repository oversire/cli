package group

import (
	"context"
	"net/http"
	"time"

	"github.com/oversire/cli/wire"
)

// shareAfter is the time from a change to the send of the shared pages. Changes in this time go in one send.
const shareAfter = 2 * time.Second

// share is a page that the home sends to each member.
type share struct {
	path string
	page func() any
}

// Share sends page() to each other member daemon with PUT path while this machine is the home: at the start, a short
// time after changed, and when a member answers again. Call it before Run.
func (s *Syncer) Share(path string, page func() any) (changed func()) {
	s.shares = append(s.shares, share{path, page})
	return func() {
		select {
		case s.changedShares <- struct{}{}:
		default:
		}
	}
}

// deliver sends the shared pages to each member that does not have them. A member that fails gets them again at the
// next call. Only Run calls it.
func (s *Syncer) deliver(ctx context.Context) {
	if !s.Home() {
		clear(s.have)
		return
	}
	for _, m := range s.others() {
		if s.have[m.Machine] {
			continue
		}
		ok := true
		for _, sh := range s.shares {
			ok = s.send(ctx, http.MethodPut, sh.path, sh.page(), []wire.GroupMember{m}) && ok
		}
		s.have[m.Machine] = ok
	}
}
