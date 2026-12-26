package artifact

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/live"

	art "github.com/oversire/cli/internal/artifact"
)

// draftTick is the scan rate of the watcher of a draft.
const draftTick = 250 * time.Millisecond

// draftFrameWindow is the least time between two frames of the draft of one artifact.
const draftFrameWindow = 2 * time.Second

// liveEntry is the stream of the draft of one artifact: the hub of its viewers, the watcher
// of its folder, and the throttle of its frames.
type liveEntry struct {
	hub    *live.Hub
	cancel context.CancelFunc
	id     string

	mu        sync.Mutex
	lastFrame time.Time
	trailing  *time.Timer
}

// liveHubs keeps the stream of the draft of each artifact that a viewer listens to.
type liveHubs struct {
	mu      sync.Mutex
	entries map[string]*liveEntry
}

func newLiveHubs() *liveHubs { return &liveHubs{entries: map[string]*liveEntry{}} }

// get gives the entry of the draft of an artifact, and starts its watcher on the first call.
func (s *Service) get(rec Record) *liveEntry {
	s.hubs.mu.Lock()
	defer s.hubs.mu.Unlock()
	if e, ok := s.hubs.entries[rec.ID]; ok {
		return e
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := &liveEntry{hub: live.NewHub(s.DraftDir(rec.ID)), cancel: cancel, id: rec.ID}
	s.hubs.entries[rec.ID] = e
	// A stream that connects gets the last timeline first.
	e.hub.SendTimeline(s.timeline(rec))
	w := live.NewWatcher(s.DraftDir(rec.ID), draftTick)
	changes := make(chan live.Change, 8)
	go func() { _ = w.Run(ctx, changes) }()
	go func() {
		for {
			select {
			case c := <-changes:
				s.publishDraft(e, c)
			case <-ctx.Done():
				return
			}
		}
	}()
	return e
}

// release stops the watcher of an artifact when its last viewer left.
func (s *Service) release(id string) {
	s.hubs.mu.Lock()
	defer s.hubs.mu.Unlock()
	e, ok := s.hubs.entries[id]
	if !ok {
		return
	}
	if e.hub.Clients() > 0 {
		return
	}
	e.cancel()
	delete(s.hubs.entries, id)
}

// publishDraft sends the changed paths to the viewers and tells the change, at most once
// each window. A change inside the window sets a trailing one.
func (s *Service) publishDraft(e *liveEntry, c live.Change) {
	e.hub.Send(c)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if e.trailing == nil && now.Sub(e.lastFrame) >= draftFrameWindow {
		e.lastFrame = now
		s.draftChanged(e)
		return
	}
	if e.trailing != nil {
		return
	}
	delay := draftFrameWindow - now.Sub(e.lastFrame)
	if delay < 0 {
		delay = 0
	}
	e.trailing = time.AfterFunc(delay, func() {
		e.mu.Lock()
		e.trailing = nil
		e.lastFrame = time.Now()
		e.mu.Unlock()
		s.draftChanged(e)
	})
}

// draftChanged tells of a change of a draft, and sends the timeline that counts the change.
func (s *Service) draftChanged(e *liveEntry) {
	s.onChange()
	if rec, ok := s.book.Get(e.id); ok {
		s.pushTimeline(rec)
	}
}

// PageView is what a host page shows. Draft frames the draft folder as version 1 of its id;
// else the page shows version N (0 is the newest). Follow says that the page follows the newest
// state, so the change stream patches it. A page that does not follow is a fixed view of one
// version: it takes only the timeline events of the stream.
type PageView struct {
	N      int
	Draft  bool
	Follow bool
}

// HostPage gives the cap and the options of the host page of rec, with a new page key of DefaultLinkTTL.
// An owner page gets the version picker with the timeline, the count of versions, and the change
// stream when the draft folder exists. Its Export control takes the draft folder with ?draft=1, else
// the version with ?v=<n>. viewer is "owner" for the pages of the owner, or the share viewer of a
// share link (OVERSIRE-1005): a share page has no Share control, no picker and no stream, and its
// export route is under /share/.
func (s *Service) HostPage(ctx context.Context, rec Record, v PageView, viewer string) (hostCap string, opts artifacts.HostPageOptions, err error) {
	n := v.N
	if n == 0 {
		n = rec.LatestVersion()
	}
	base := "/artifacts/" + rec.LinkToken
	id, state := rec.ID, artifacts.HostSaved
	export := &artifacts.HostExport{URL: base + "/export?v=" + strconv.Itoa(n)}
	if v.Draft {
		id, state = rec.ID+art.DraftSuffix, artifacts.HostLive
		export.URL = base + "/export?draft=1"
	}
	reload := ""
	if viewer == "owner" {
		if s.HasDraft(rec.ID) {
			reload = base + "/events"
		}
	} else if share, ok := s.shares.ByID(strings.TrimPrefix(viewer, "share:")); ok {
		// The export of a share page goes through the share link, not the owner link.
		export.URL = "/share/" + share.Token + "/export?v=" + strconv.Itoa(n)
	}
	if fsys := s.bundleFS(rec, n, v.Draft); fsys != nil {
		export.Formats, _ = s.formatsOf(ctx, fsys)
	}
	l, err := s.host.Link(ctx, id, n, viewer, artifacts.DefaultLinkTTL)
	if err != nil {
		return "", opts, err
	}
	hostCap = strings.TrimSuffix(strings.TrimPrefix(l.HostURL, "/h/"), "/")
	opts = artifacts.HostPageOptions{Bridge: "/bridge", Reload: reload, State: state, Of: len(rec.Versions), Export: export}
	if viewer == "owner" {
		// The owner page gets the version picker, the Share popover, the session chip and, on a
		// canvas, a page or a doc, the comment layer. A React page has no picker, and a design
		// system has no page to point at. A draft view has version 0: a state in progress.
		tl := s.timeline(rec)
		opts.Timeline, opts.Follow = &tl, v.Follow
		opts.VersionURL, opts.LatestURL, opts.Snapshot = base+"/v/{n}", base, base+"/snapshot"
		opts.Share = &artifacts.HostShare{URL: base + "/shares", Version: rec.LatestVersion(), Scopes: s.hostScopes()}
		opts.Session = &artifacts.HostSession{URL: base + "/session"}
		if rec.Kind != "react" && rec.Kind != KindDesignSystem {
			opts.Comments = &artifacts.HostComments{URL: base + "/comments", Version: n, Crop: base + "/comments/{comment}/crop.png"}
			if v.Draft {
				opts.Comments.Version = 0
			}
		}
	}
	return hostCap, opts, nil
}

// Host gives the page host of the library.
func (s *Service) Host() *artifacts.Host { return s.host }

// DraftStream gives the stream of the draft of rec. The caller calls release when its viewer left.
func (s *Service) DraftStream(rec Record) (hub *live.Hub, release func()) {
	return s.get(rec).hub, func() { s.release(rec.ID) }
}
