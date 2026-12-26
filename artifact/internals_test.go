package artifact

import (
	"context"
	"image/draw"
	"time"

	"github.com/trebi-ai/trebi-artifacts"

	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/session"
)

// This file gives the tests of package artifact_test the private parts that they read or change.

var (
	AnchorLine      = anchorLine
	CapabilityNames = capabilityNames
	DiffSums        = diffSums
	ErrNoID         = errNoID
	ErrUnknownTopic = errUnknownTopic
	FeedbackMessage = feedbackMessage
	MarkColor       = markColor
	MarkEdge        = markEdge
	NewReanchorer   = newReanchorer
	NormalizeDesign = normalizeDesign
	ReportOf        = reportOf
)

const (
	CropExt             = cropExt
	MaxFeedbackComments = maxFeedbackComments
	MaxFeedbackMessage  = maxFeedbackMessage
	ReserveFor          = reserveFor
	RetryFor            = retryFor
	SnapshotExt         = snapshotExt
	SnapshotLabel       = snapshotLabel
	WaitGrace           = waitGrace
)

type (
	CanvasSystem = canvasSystem
	V1Record     = v1Record
)

func HouseCSS() []byte { return houseCSS }

// DrawMark draws the mark of an anchor on a crop of clip with the scale 1.
func DrawMark(dst draw.Image, clip artifacts.Box, kind artifacts.AnchorKind, box artifacts.Box, at artifacts.Point) {
	mark{kind: kind, box: box, at: at, clip: clip, scale: 1}.draw(dst)
}

func (s *Service) Book() *Book           { return s.book }
func (s *Service) SetBook(b *Book)       { s.book = b }
func (s *Service) Root() string          { return s.root }
func (s *Service) Shares() *ShareBook    { return s.shares }
func (s *Service) Store() *DraftStore    { return s.store }
func (s *Service) Links() *sessionLinks  { return s.links }
func (s *Service) Reanchor() *reanchorer { return s.reanchor }

func (s *Service) SetAccounts(a AccountLookup) { s.accounts = a }
func (s *Service) SetBatches(b BatchSink)      { s.batches = b }
func (s *Service) SetGroup(g Group)            { s.group = g }
func (s *Service) SetHome(f func() string)     { s.home = f }
func (s *Service) SetMachine(name string)      { s.machine = name }
func (s *Service) SetOnChange(f func())        { s.onChange = f }
func (s *Service) SetWeb(f func() string)      { s.web = f }

// The clock of the service and the clock of its DOM copies.
func (s *Service) SetNow(f func() time.Time)         { s.now = f }
func (s *Service) SetSnapshotNow(f func() time.Time) { s.snapshots.now = f }

func (s *Service) SetFindBrowser(f func() (string, error)) { s.findBrowser = f }
func (s *Service) SetRenderer(r artifacts.Renderer)        { s.renderer = r }
func (s *Service) RenderWait() time.Duration               { return s.renderWait }
func (s *Service) SetRenderWait(d time.Duration)           { s.renderWait = d }

// RestartCrops gives the service a new crop worker on the same folder, as a new daemon does.
func (s *Service) RestartCrops() { s.crops = newCrops(s.crops.dir, s) }

// HubCount gives the number of live hubs.
func (s *Service) HubCount() int {
	s.hubs.mu.Lock()
	defer s.hubs.mu.Unlock()
	return len(s.hubs.entries)
}

func (s *Service) MintSnapshot(path, base string) string { return s.snapshots.mint(path, base) }
func (s *Service) Scopes() []ShareScope                  { return s.scopes() }

func (s *Service) Timeline(rec Record) artifacts.HostTimeline { return s.timeline(rec) }

func (s *Service) PublishMac(rec *Record, version int) art.ArtifactCopy {
	return s.publishMac(rec, version)
}

func (b *Book) Records() map[string]Record { return b.records }

func (c *crops) File(artifact, comment, ext string) string { return c.file(artifact, comment, ext) }

func (f *Feedback) Kick(ctx context.Context)     { f.kick(ctx) }
func (f *Feedback) Present(artifact string) bool { return f.present(artifact) }

func (f *Feedback) SendRuntime(ctx context.Context, artifact, batch string) {
	f.sendRuntime(ctx, artifact, batch)
}

func (l *sessionLinks) View(artifact string, link *SessionLink) art.ArtifactSessionLink {
	return l.view(artifact, link)
}

func (l *sessionLinks) Info(s session.DaemonSession) art.ArtifactSession { return l.info(s) }

func (r *reanchorer) Versions() func(id string) []int     { return r.versions }
func (r *reanchorer) SetVersions(f func(id string) []int) { r.versions = f }
