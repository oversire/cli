package fleet

// The hooks of package fleet_test. Its tests drive the package with the real routes and the real HTTP client, and
// these packages import fleet.

import (
	"context"
	"log/slog"
	"net/netip"
	"time"
)

type (
	Stored               = stored
	Payload              = payload
	HomeMovedPayload     = homeMovedPayload
	HomeRecoveredPayload = homeRecoveredPayload
)

const (
	KeySize            = keySize
	CodeAlphabet       = codeAlphabet
	SecretAccount      = secretAccount
	MaxRecordBytes     = maxRecordBytes
	MemberTombstoneTTL = memberTombstoneTTL
	RecoverSilence     = recoverSilence
	CloudSoon          = cloudSoon
	CloudStart         = cloudStart
)

var (
	MergeGroups = merge
	Normalize   = normalize
	SameContent = sameContent
	DecodeKeys  = decodeKeys
	NewCode     = newCode
	MatchPeer   = matchPeer
	ShortName   = shortName
	OrderAddrs  = orderAddrs
	RouteHeads  = routeHeads
)

type Candidate struct {
	Base   string
	Verify bool
}

func MemberURLs(m GroupMember, from netip.Addr, peers []Peer) []Candidate {
	out := []Candidate{}
	for _, c := range memberURLs(m, from, peers) {
		out = append(out, Candidate{c.base, c.verify})
	}
	return out
}

func PeerDo(r Remote) func(ctx context.Context, method, url, token string, in, out any) (int, error) {
	return peerClient{remote: r}.do
}

func (s *Roster) Path() string { return s.path }

func (j *Joins) SetPollEvery(d time.Duration) { j.pollEvery = d }
func (j *Joins) SetRows(r Rows)               { j.rows = r }

func (s *Syncer) SetEvery(d time.Duration)      { s.every = d }
func (s *Syncer) SetShareAfter(d time.Duration) { s.shareAfter = d }
func (s *Syncer) SetLog(l *slog.Logger)         { s.log = l }
func (s *Syncer) SetTailnet(t Tailnet)          { s.tailnet = t }

func (s *Syncer) Deliver(ctx context.Context)               { s.deliver(ctx) }
func (s *Syncer) Round(ctx context.Context)                 { s.round(ctx) }
func (s *Syncer) PokeAll(ctx context.Context)               { s.pokeAll(ctx) }
func (s *Syncer) RefreshSelf(ctx context.Context)           { s.refreshSelf(ctx) }
func (s *Syncer) Member(machine string) (GroupMember, bool) { return s.member(machine) }
func (s *Syncer) SendToOthers(ctx context.Context, method, path string, body any) {
	s.send(ctx, method, path, body, s.others())
}

func (s *Syncer) PullOne(ctx context.Context, m GroupMember, hint netip.Addr) {
	s.pullOne(ctx, m, hint)
}

// Pull reads the roster of m at the addresses of its record.
func (s *Syncer) Pull(ctx context.Context, m GroupMember) (unauthorized bool, err error) {
	return s.pull(ctx, m, memberURLs(m, netip.Addr{}, nil))
}

func (s *Syncer) SinceSeen(m GroupMember, force bool) (time.Duration, string) {
	return s.sinceSeen(m, force)
}

// NextPoke takes a poke that waits.
func (s *Syncer) NextPoke() (machine string, addr netip.Addr, ok bool) {
	select {
	case p := <-s.pokes:
		return p.machine, p.addr, true
	default:
		return "", netip.Addr{}, false
	}
}

// LogRows is the count of the rows in the op log.
func (l *Records) LogRows() (n int, err error) {
	ctx := context.Background()
	err = l.db.Read(ctx).QueryRowContext(ctx, "SELECT COUNT(*) FROM fleet_ops").Scan(&n)
	return n, err
}

// Held is the count of the leases in the book.
func (b *LeaseBook) Held() int { return len(b.byName) }

func (w *WebBase) Refresh(ctx context.Context) { w.refresh(ctx) }

func (s *CloudSync) Options() CloudOptions { return s.o }
