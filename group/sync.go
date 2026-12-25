package group

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	// SyncEvery is the time between two pulls of the roster of each member.
	SyncEvery = 60 * time.Second
	// ProbeTimeout is the time limit of one whoami probe, in Discover and before a dial of an address that is not in the roster.
	ProbeTimeout = time.Second
	// copyTimeout is the time limit of the order to a member to copy the stores of the old home. The member copies the
	// whole home store, the tickets and their files before it answers.
	copyTimeout = 10 * time.Minute
	// recoverSilence is the time that the old home must be silent before a member recovers the home.
	recoverSilence = 15 * time.Minute
	// probeHomeTimeout is the time limit of all the probes of the old home in a recovery.
	probeHomeTimeout = 5 * time.Second
	// recoverTimeout is the time limit of the takers in a recovery. The old home does not answer, so each taker stops
	// at once with offline.
	recoverTimeout = 20 * time.Second
)

// Syncer keeps the roster the same on all members: it pulls GET /v1/group from each member, and pokes them after a local change.
type Syncer struct {
	Rows Rows // device.revoked; nil writes no rows

	store    *Store
	peers    peerClient
	tailnet  func(context.Context) ([]server.Peer, error)
	log      *slog.Logger
	every    time.Duration
	pokes    chan poke
	takers   []HomeTaker
	required RequiredTaker // nil: none
	follower Follower
	goos     string // empty: this machine

	shares        []share
	shareAfter    time.Duration
	changedShares chan struct{}
	have          map[string]bool // the members that have the shared pages

	selfAddrs func(context.Context) ([]netip.Addr, error)
	mu        sync.Mutex
	logged    map[string]bool // "machine base" pairs that the log named
}

// Follower takes the version that the home runs (update.Loop).
type Follower interface{ Follow(version string) }

// poke is a call of POST /v1/group/poke: the machine and the address that it called from.
type poke struct {
	machine string
	addr    netip.Addr
}

// NewSyncer makes a syncer. tailnet gives the peers for discovery (server.Tailnet.Peers); nil means no discovery.
func NewSyncer(store *Store, tailnet func(context.Context) ([]server.Peer, error), log *slog.Logger) *Syncer {
	if log == nil {
		log = slog.Default()
	}
	return &Syncer{store: store, peers: peerClient{&http.Client{Timeout: 10 * time.Second}}, tailnet: tailnet, log: log,
		every: SyncEvery, pokes: make(chan poke, 16), logged: map[string]bool{},
		shareAfter: shareAfter, changedShares: make(chan struct{}, 1), have: map[string]bool{}}
}

// Run pulls from all members at the start and each SyncEvery, pokes the members after a local change,
// and pulls from a member that poked this machine. It returns when ctx is done.
func (s *Syncer) Run(ctx context.Context) error {
	t := time.NewTicker(s.every)
	defer t.Stop()
	s.round(ctx)
	var due <-chan time.Time
	for {
		s.deliver(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			s.round(ctx)
		case <-s.store.Changed():
			s.pushRekey(ctx)
			s.pokeAll(ctx)
		case p := <-s.pokes:
			if m, ok := s.member(p.machine); ok {
				s.pullOne(ctx, m, p.addr)
			}
		case <-s.changedShares:
			due = time.After(s.shareAfter)
		case <-due:
			due = nil
			clear(s.have)
		}
	}
}

// others gives the members other than this machine.
func (s *Syncer) others() []wire.GroupMember {
	g, ok := s.store.Snapshot()
	if !ok {
		return nil
	}
	self := s.store.Self().Machine
	return slices.DeleteFunc(g.Members, func(m wire.GroupMember) bool { return m.Machine == self })
}

func (s *Syncer) member(machine string) (wire.GroupMember, bool) {
	for _, m := range s.others() {
		if m.Machine == machine {
			return m, true
		}
	}
	return wire.GroupMember{}, false
}

// round pulls from each member. When each member that answers refuses the credential of this machine,
// the machine was removed: it resets to a new group of one.
func (s *Syncer) round(ctx context.Context) {
	s.refreshSelf(ctx)
	s.pushRekey(ctx)
	others := s.others()
	if len(others) == 0 {
		return
	}
	peers := s.livePeers(ctx)
	answered, refused := 0, 0
	for _, m := range others {
		unauthorized, err := s.pull(ctx, m, memberURLs(m, netip.Addr{}, peers))
		switch {
		case errors.Is(err, ErrRemoved):
			s.reset("removed in the roster of " + m.Machine)
			return
		case unauthorized:
			answered++
			refused++
		case err == nil:
			answered++
		default:
			delete(s.have, m.Machine)
			s.log.Debug("group pull failed", "member", m.Machine, "err", err)
		}
	}
	if refused > 0 && refused == answered {
		s.reset("all members refuse the credential")
	}
}

func (s *Syncer) pullOne(ctx context.Context, m wire.GroupMember, hint netip.Addr) {
	if _, err := s.pull(ctx, m, memberURLs(m, hint, s.livePeers(ctx))); errors.Is(err, ErrRemoved) {
		s.reset("removed in the roster of " + m.Machine)
	}
}

func (s *Syncer) reset(why string) {
	s.log.Warn("group reset", "why", why)
	if err := s.store.Reset(); err != nil {
		s.log.Error("group reset failed", "err", err)
	}
}

// pull gets the roster of m from the first candidate that answers, and merges it.
// unauthorized is true when a candidate from the roster or a poke refuses each credential of this machine.
func (s *Syncer) pull(ctx context.Context, m wire.GroupMember, cands []candidate) (unauthorized bool, err error) {
	_, code, err := s.reach(ctx, m, cands, func(base string) (int, error) {
		code := 0
		for _, token := range s.store.Tokens() {
			var g wire.Group
			c, err := s.peers.do(ctx, http.MethodGet, base+"/v1/group", token, nil, &g)
			if c == http.StatusUnauthorized {
				code = c
				continue
			}
			if err != nil {
				return c, err
			}
			s.store.Seen(m.Machine)
			if err := s.merge(m.Machine, g); err != nil && !errors.Is(err, ErrOtherGroup) {
				return c, err
			}
			s.follow()
			return c, nil
		}
		return code, nil
	})
	return code == http.StatusUnauthorized, err
}

// merge takes the roster of from into the store. When the merge moves the home away from this machine, it logs that
// this machine is a WORKER now.
func (s *Syncer) merge(from string, remote wire.Group) error {
	_, before := s.store.Info()
	changed, err := s.store.Merge(from, remote)
	out, ok := s.store.Snapshot()
	if err == nil && changed && ok && before == s.store.Self().Machine && out.Home != before {
		s.log.Info(fmt.Sprintf("%s is the home now (epoch %d). This machine is a WORKER.", out.Home, out.HomeEpoch),
			"home", out.Home, "epoch", out.HomeEpoch)
	}
	return err
}

// reach calls each candidate in order, until one gives an HTTP answer. It returns that answer.
// A candidate with verify must name m in whoami first. A transport error, or a 401 from a candidate with verify, goes to the next.
func (s *Syncer) reach(ctx context.Context, m wire.GroupMember, cands []candidate, call func(base string) (code int, err error)) (base string, code int, err error) {
	err = fmt.Errorf("no address for %s", m.Machine)
	for _, c := range cands {
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		if c.verify && !s.verified(ctx, m, c.base) {
			err = fmt.Errorf("%s does not answer as %s", c.base, m.Machine)
			continue
		}
		code, callErr := call(c.base)
		switch {
		case code == 0 && callErr != nil:
			err = callErr
		case code == http.StatusUnauthorized && c.verify:
			err = fmt.Errorf("%s refuses the credential", c.base)
		default:
			s.logFallback(m, c.base)
			return c.base, code, callErr
		}
	}
	return "", 0, err
}

// verified tells if the daemon at base is machine m of the group of this machine.
func (s *Syncer) verified(ctx context.Context, m wire.GroupMember, base string) bool {
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	var info wire.DaemonInfo
	if _, err := s.peers.do(ctx, http.MethodGet, base+"/v1/whoami", "", nil, &info); err != nil {
		return false
	}
	id, _ := s.store.Info()
	return info.Machine == m.Machine && info.Group == id
}

// logFallback names a base that is not the first stored address of m. It writes one line for each machine and base.
func (s *Syncer) logFallback(m wire.GroupMember, base string) {
	if base == memberURL(m.Addrs, m.Host, m.Port) {
		return
	}
	key := m.Machine + " " + base
	s.mu.Lock()
	seen := s.logged[key]
	s.logged[key] = true
	s.mu.Unlock()
	if !seen {
		s.log.Info("group: member reached at another address", "member", m.Machine, "base", base)
	}
}

// livePeers gives the peers of the tailnet, or nil without Tailscale.
func (s *Syncer) livePeers(ctx context.Context) []server.Peer {
	if s.tailnet == nil {
		return nil
	}
	peers, err := s.tailnet(ctx)
	if err != nil {
		s.log.Debug("group: tailnet peers", "err", err)
		return nil
	}
	return peers
}

// send calls each member of to with the first credential that it accepts. It tells if each call passed.
func (s *Syncer) send(ctx context.Context, method, path string, body any, to []wire.GroupMember) bool {
	if len(to) == 0 {
		return true
	}
	peers, ok := s.livePeers(ctx), true
	for _, m := range to {
		_, _, err := s.reach(ctx, m, memberURLs(m, netip.Addr{}, peers), func(base string) (int, error) {
			code := 0
			for _, token := range s.store.Tokens() {
				c, err := s.peers.do(ctx, method, base+path, token, body, nil)
				if c == http.StatusUnauthorized {
					code = c
					continue
				}
				return c, err
			}
			return code, fmt.Errorf("%s refuses the credential", base)
		})
		if err != nil {
			ok = false
			s.log.Debug("group call failed", "member", m.Machine, "path", path, "err", err)
		}
	}
	return ok
}

// WithSelfAddrs sets the source of the addresses of this machine. Each round writes them to the roster.
func (s *Syncer) WithSelfAddrs(f func(context.Context) ([]netip.Addr, error)) *Syncer {
	s.selfAddrs = f
	return s
}

func (s *Syncer) refreshSelf(ctx context.Context) {
	if s.selfAddrs == nil {
		return
	}
	addrs, err := s.selfAddrs(ctx)
	if err != nil || len(addrs) == 0 {
		return
	}
	if _, err := s.store.SetSelfAddrs(addrStrings(addrs)); err != nil {
		s.log.Warn("group: save the addresses of this machine", "err", err)
	}
}

// WithOS sets the OS of this machine, as GOOS. Empty means the present machine.
func (s *Syncer) WithOS(goos string) *Syncer {
	s.goos = goos
	return s
}

// windows tells if this machine cannot be the home (OVERSIRE-1191).
func (s *Syncer) windows() bool { return cmp.Or(s.goos, runtime.GOOS) == "windows" }

// WithFollower sets the taker of the home version. A member calls it after each pull.
func (s *Syncer) WithFollower(f Follower) *Syncer {
	s.follower = f
	return s
}

// follow gives the version of the home to the follower. The home gives nothing.
func (s *Syncer) follow() {
	g, ok := s.store.Snapshot()
	if !ok || s.follower == nil || g.Home == s.store.Self().Machine {
		return
	}
	for _, m := range g.Members {
		if m.Machine == g.Home && m.Version != "" {
			s.follower.Follow(m.Version)
		}
	}
}

// Home tells if this machine is the home. A machine with no group is its own home.
func (s *Syncer) Home() bool {
	_, home := s.store.Info()
	return home == "" || home == s.store.Self().Machine
}

// HintUpdate asks one other member to check for an update now.
func (s *Syncer) HintUpdate(ctx context.Context, machine string) (known, sent bool) {
	m, ok := s.member(machine)
	return ok, ok && s.send(ctx, http.MethodPost, "/v1/update?hint=1", map[string]string{}, []wire.GroupMember{m})
}

// HintUpdates asks each other member to check for an update now. A member that does not answer follows at its next pull.
func (s *Syncer) HintUpdates(ctx context.Context) {
	s.send(ctx, http.MethodPost, "/v1/update?hint=1", map[string]string{}, s.others())
}

func (s *Syncer) pokeAll(ctx context.Context) {
	s.send(ctx, http.MethodPost, "/v1/group/poke", map[string]string{}, s.others())
}

// rekeyBody carries a new secret from member to member after a rotate. Only daemons send and get it.
type rekeyBody struct {
	Secret string `json:"secret"`
}

func (s *Syncer) pushRekey(ctx context.Context) {
	if secret, ok := s.store.Rekey(); ok {
		s.send(ctx, http.MethodPost, "/v1/group/rekey", rekeyBody{Secret: secret}, s.others())
	}
}

// HomeTaker copies the state of the old home to this machine before this machine becomes home (store.Routes, events.Routes).
// offline is true when the old home does not answer; the move then goes on.
type HomeTaker interface {
	TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error)
}

// WithHomeTaker adds a taker that POST /v1/group/take-home runs: the home asks this machine to copy its stores before
// the home moves here. The takers run in order.
func (s *Syncer) WithHomeTaker(t HomeTaker) *Syncer {
	s.takers = append(s.takers, t)
	return s
}

// RequiredTaker copies data that has no other copy. A move of the home stops without it, also in a group with a
// cloud.
type RequiredTaker interface {
	HomeTaker
	// Feature gives the daemon feature that a new home needs for the data of this machine, or "" when there is none.
	Feature(ctx context.Context) (string, error)
	// Release ends what a copy from this machine stopped, after a move that failed.
	Release()
}

// WithRequiredTaker adds the taker that runs first.
func (s *Syncer) WithRequiredTaker(t RequiredTaker) *Syncer {
	s.required = t
	return s
}

// homeMove is the answer of POST /v1/group/home and POST /v1/group/take-home.
type homeMove struct {
	OK      bool `json:"ok"`
	Records int  `json:"records,omitempty"`
	Offline bool `json:"offline,omitempty"`
}

// takeHome runs the takers when machine is this machine and the old home is another member. With a cloud only the
// required taker runs. When the old home does not answer the required taker, the move stops, unless force is true.
// A Windows machine refuses before the copy.
func (s *Syncer) takeHome(ctx context.Context, machine string, force bool) (homeMove, error) {
	if s.windows() {
		return homeMove{}, server.Refuse(server.Conflict, "%s", wire.NoWindowsHome)
	}
	out := homeMove{OK: true}
	g, found := s.store.Snapshot()
	if !found || machine != s.store.Self().Machine || g.Home == machine {
		return out, nil
	}
	var takers []HomeTaker
	if s.required != nil {
		takers = append(takers, s.required)
	}
	if g.Cloud == nil {
		takers = append(takers, s.takers...)
	}
	old, isMember := s.member(g.Home)
	if !isMember || len(takers) == 0 {
		return out, nil
	}
	base := memberURL(old.Addrs, old.Host, old.Port)
	if c := memberURLs(old, netip.Addr{}, s.livePeers(ctx)); len(c) > 0 {
		base = c[0].base
	}
	token := ""
	if t := s.store.Tokens(); len(t) > 0 {
		token = t[0]
	}
	for i, t := range takers {
		n, offline, err := t.TakeHome(ctx, base, token)
		if err != nil {
			return out, fmt.Errorf("group: copy the state of %s: %w", old.Machine, err)
		}
		if offline && i == 0 && s.required != nil && !force {
			return out, server.Refuse(server.Conflict, "%s does not answer. The tickets of OverSire, if there are any, are only on that machine. Wait for it. If %s is lost, use --force and restore a backup of the tickets.", old.Machine, old.Machine)
		}
		out.Records += n
		out.Offline = out.Offline || offline
	}
	return out, nil
}

// orderTakeHome asks the member machine to copy the stores of the old home (POST /v1/group/take-home). It gives the
// count of that copy. Only an address that answers whoami as the member gets the order. The call has the limit
// copyTimeout. Errors: the member is not in the roster, no address of the member answers, or the member answers
// another code than 200.
func (s *Syncer) orderTakeHome(ctx context.Context, machine string) (homeMove, error) {
	m, ok := s.member(machine)
	if !ok {
		return homeMove{}, fmt.Errorf("%w: %s", ErrNotFound, machine)
	}
	var out homeMove
	copier := peerClient{&http.Client{Timeout: copyTimeout}}
	cands := memberURLs(m, netip.Addr{}, s.livePeers(ctx))
	for i := range cands {
		cands[i].verify = true
	}
	old := fmt.Errorf("%s runs an old oversire. Update it, then make it the home.", machine)
	need := []string{wire.FeatureActions}
	if s.required != nil {
		feature, err := s.required.Feature(ctx)
		if err != nil {
			return homeMove{}, err
		}
		if feature != "" {
			need = append(need, feature)
		}
	}
	base, code, err := s.reach(ctx, m, cands, func(base string) (int, error) {
		// The copy of an older daemon refuses the newest collections, and one refused op stops it.
		var info wire.DaemonInfo
		if c, err := s.peers.do(ctx, http.MethodGet, base+"/v1/whoami", "", nil, &info); err != nil {
			return c, err
		}
		if slices.ContainsFunc(need, func(f string) bool { return !slices.Contains(info.Features, f) }) {
			return http.StatusOK, old
		}
		refused := 0
		for _, token := range s.store.Tokens() {
			c, err := copier.do(ctx, http.MethodPost, base+"/v1/group/take-home", token, map[string]string{}, &out)
			if c == http.StatusUnauthorized {
				refused = c
				continue
			}
			return c, err
		}
		return refused, nil
	})
	var re *RemoteError
	switch {
	case base == "":
		return homeMove{}, fmt.Errorf("%s does not answer. The home does not change.", machine)
	case errors.As(err, &re) && re.Code == http.StatusNotFound:
		return homeMove{}, old
	case err != nil:
		return homeMove{}, err
	case code != http.StatusOK:
		return homeMove{}, fmt.Errorf("%s answered %d %s. The home does not change.", machine, code, http.StatusText(code))
	}
	return out, nil
}

// homeRefusal is the 409 body of POST /v1/group/home on a daemon that is not the home.
type homeRefusal struct {
	Error string `json:"error"`
	Home  string `json:"home"`
}

// moveHome is POST /v1/group/home. Only the home sets the home. Before the home moves to another member, that member
// copies the stores of the old home (orderTakeHome). A member that does not answer stops the move. The move writes
// the group.home_changed row. A POST for the current home copies nothing and writes no row.
func (s *Syncer) moveHome(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Machine string `json:"machine"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if !s.Home() {
		_, home := s.store.Info()
		server.WriteJSON(w, http.StatusConflict, homeRefusal{Error: "Only " + home + " can change the home.", Home: home})
		return
	}
	var out homeMove
	if _, other := s.member(in.Machine); other {
		var err error
		if out, err = s.orderTakeHome(r.Context(), in.Machine); err != nil {
			if s.required != nil {
				s.required.Release()
			}
			server.WriteError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	_, before := s.store.Info()
	err := s.store.SetHome(in.Machine)
	if err == nil && before != in.Machine {
		s.homeMoved(r, before, in.Machine, out.Records)
	}
	reply(w, out, err)
}

// homeMovedPayload is the payload of the group.home_changed row.
type homeMovedPayload struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Records int    `json:"records"`
}

// homeMoved writes the group.home_changed row of a move of the home. from is the old home and to the new home.
// records is the count of the copy that the new home made.
func (s *Syncer) homeMoved(r *http.Request, from, to string, records int) {
	if s.Rows == nil {
		return
	}
	g, _ := s.store.Snapshot()
	who := server.WhoCalls(r, s.store.Self().Machine)
	at := s.store.clock()
	summary := fmt.Sprintf("Home moved from %s to %s", from, to)
	if records > 0 {
		summary += fmt.Sprintf(": %d records moved", records)
	}
	payload, _ := json.Marshal(homeMovedPayload{From: from, To: to, Records: records})
	s.Rows.AddFor(r.Context(), wire.DaemonSession{}, wire.EventDraft{ID: fmt.Sprintf("group:%s:home:%d", g.ID, at.UnixMilli()), At: at,
		Kind: wire.KindGroupHomeChanged, ActorType: who.Type, Actor: who.Name, Via: who.Via, Summary: summary, Payload: payload})
}

// homeRecovery is the answer of POST /v1/group/recover-home. records is 0 in a recovery: the old home does not
// answer, and the apps push their stores.
type homeRecovery struct {
	OK            bool `json:"ok"`
	Records       int  `json:"records"`
	SilentSeconds int  `json:"silentSeconds"`
}

// homeRecoveredPayload is the payload of the group.home_recovered row.
type homeRecoveredPayload struct {
	From          string `json:"from"`
	To            string `json:"to"`
	SilentSeconds int    `json:"silentSeconds"`
	Forced        bool   `json:"forced"`
	Records       int    `json:"records"`
}

// OfflineFor gives a duration as short text for a person: "3 h 4 min", "12 min", "45 s". A negative duration is 0.
func OfflineFor(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d >= time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	case d >= time.Minute:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	default:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
}

// recoverHome is POST /v1/group/recover-home. A WORKER runs it when the home machine is lost. The old home must not
// answer, and must be silent for recoverSilence, else force must be true. The takers run: the old home does not
// answer, so each gives offline. Then this machine is the home with the next homeEpoch, and the move writes the
// group.home_recovered row. A guard that refuses answers 409 and changes nothing.
func (s *Syncer) recoverHome(w http.ResponseWriter, r *http.Request) {
	if s.windows() {
		server.WriteError(w, http.StatusConflict, wire.NoWindowsHome)
		return
	}
	var in struct {
		From  string `json:"from"`
		Force bool   `json:"force"`
	}
	if err := readJSON(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	g, found := s.store.Snapshot()
	if !found {
		writeErr(w, ErrNoGroup)
		return
	}
	self, home := s.store.Self().Machine, g.Home
	refuse := func(msg string) { server.WriteJSON(w, http.StatusConflict, homeRefusal{Error: msg, Home: home}) }
	isMember := slices.ContainsFunc(g.Members, func(m wire.GroupMember) bool { return m.Machine == self })
	switch {
	case home == self || !isMember:
		refuse(home + " is the home. Run the command on a member that is not the home.")
		return
	case g.Cloud != nil:
		server.WriteError(w, http.StatusConflict, "A group with a cloud recovers through the hub.")
		return
	case in.From != home:
		refuse(home + " is the home, not " + in.From + ".")
		return
	}
	old, _ := s.member(home)
	if s.homeAnswers(r.Context(), old, probeHomeTimeout) {
		refuse(home + " answers. Use Make home on " + home + ".")
		return
	}
	silent, msg := s.sinceSeen(old, in.Force)
	if msg != "" {
		refuse(msg)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), recoverTimeout)
	defer cancel()
	move, err := s.takeHome(ctx, self, in.Force)
	switch {
	case server.Conflict.Of(err):
		refuse(err.Error())
		return
	case err != nil:
		server.WriteError(w, http.StatusBadGateway, err.Error())
		return
	}
	if err := s.store.RecoverHome(home, self); err != nil {
		writeErr(w, err)
		return
	}
	s.homeRecovered(r, home, self, silent, in.Force, move.Records)
	server.WriteJSON(w, http.StatusOK, homeRecovery{OK: true, Records: move.Records, SilentSeconds: int(silent.Seconds())})
}

// homeAnswers tells if m answers GET /v1/whoami at one of its addresses. All the probes share limit.
func (s *Syncer) homeAnswers(ctx context.Context, m wire.GroupMember, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	answered := false
	for _, c := range memberURLs(m, netip.Addr{}, s.livePeers(ctx)) {
		wg.Go(func() {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/whoami", nil)
			if err != nil {
				return
			}
			resp, err := s.peers.http.Do(req)
			if err != nil {
				return
			}
			resp.Body.Close()
			mu.Lock()
			answered = true
			mu.Unlock()
		})
	}
	wg.Wait()
	return answered
}

// sinceSeen gives the time since this machine saw m last. msg is not empty when the recovery must wait: m was seen
// less than recoverSilence ago, or this machine has no last seen time of m, and force is false.
func (s *Syncer) sinceSeen(m wire.GroupMember, force bool) (silent time.Duration, msg string) {
	if m.LastSeen == nil {
		if !force {
			return 0, m.Machine + " was never seen by this machine. Wait, or use --force if " + m.Machine + " is lost."
		}
		return 0, ""
	}
	silent = max(s.store.clock().Sub(*m.LastSeen), 0)
	if silent < recoverSilence && !force {
		msg = fmt.Sprintf("%s was seen %s ago. Wait %s more, or use --force.", m.Machine, OfflineFor(silent), OfflineFor(recoverSilence-silent))
	}
	return silent, msg
}

// homeRecovered writes the group.home_recovered row of a recovery. from is the old home and to is this machine.
// silent is the time since this machine saw from last. forced is true with force.
func (s *Syncer) homeRecovered(r *http.Request, from, to string, silent time.Duration, forced bool, records int) {
	if s.Rows == nil {
		return
	}
	g, _ := s.store.Snapshot()
	who := server.WhoCalls(r, s.store.Self().Machine)
	at := s.store.clock()
	payload, _ := json.Marshal(homeRecoveredPayload{From: from, To: to, SilentSeconds: int(silent.Seconds()), Forced: forced, Records: records})
	s.Rows.AddFor(r.Context(), wire.DaemonSession{}, wire.EventDraft{ID: fmt.Sprintf("group:%s:recovered:%d", g.ID, at.UnixMilli()), At: at,
		Kind: wire.KindGroupHomeRecovered, ActorType: who.Type, Actor: who.Name, Via: who.Via,
		Summary: fmt.Sprintf("%s is the home; %s was offline for %s", to, from, OfflineFor(silent)), Payload: payload})
}

// Discover probes GET /v1/whoami on each online peer, with a time limit of ProbeTimeout. It gives the daemons that answer.
func (s *Syncer) Discover(ctx context.Context, peers []server.Peer) []wire.DaemonInfo {
	port := s.store.Self().Port
	var mu sync.Mutex
	var wg sync.WaitGroup
	out := []wire.DaemonInfo{}
	for _, p := range peers {
		if !p.Online {
			continue
		}
		host := p.DNS
		if len(p.Addrs) > 0 {
			host = p.Addrs[0].String()
		}
		if host == "" {
			continue
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
			defer cancel()
			var info wire.DaemonInfo
			if _, err := s.peers.do(ctx, http.MethodGet, Endpoint(host, port)+"/v1/whoami", "", nil, &info); err != nil || info.Machine == "" {
				return
			}
			mu.Lock()
			out = append(out, info)
			mu.Unlock()
		})
	}
	wg.Wait()
	slices.SortFunc(out, func(a, b wire.DaemonInfo) int { return cmp.Compare(a.Machine, b.Machine) })
	return out
}

// revoked writes the device.revoked row of d. by is remove or leave.
func (s *Syncer) revoked(ctx context.Context, d wire.GroupDevice, by string, who server.Who) {
	if s.Rows != nil {
		s.Rows.AddFor(ctx, wire.DaemonSession{}, deviceRow(d, wire.KindDeviceRevoked, "revoked", "Revoked "+d.Name,
			map[string]string{"by": by}, who, s.store.clock()))
	}
}

// LeaveDevice removes the device id on its own request: a leave of an app or a CLI, or the sign out of a browser.
func (s *Syncer) LeaveDevice(ctx context.Context, id string, who server.Who) error {
	d, err := s.store.Leave(id)
	if err == nil {
		s.revoked(ctx, d, "leave", who)
	}
	return err
}

// daemonCaller gives the caller when it is a daemon of the group on Tailscale.
func daemonCaller(r *http.Request) (server.Caller, bool) {
	c, ok := server.CallerFrom(r.Context())
	return c, ok && !c.Loopback && c.IsDaemon() && c.Machine != ""
}

var errDaemonOnly = errors.New("group: only a daemon of the group can call this route")

// errHomeDaemon is the 403 of POST /v1/group/take-home: only the home daemon orders the copy of its stores.
var errHomeDaemon = errors.New("group: only the home daemon can order a copy of its stores")

// Routes gives the roster routes.
func (s *Syncer) Routes() []server.Route {
	ok := map[string]bool{"ok": true}
	return []server.Route{
		{Pattern: "GET /v1/group", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			g, found := s.store.Snapshot()
			if !found {
				writeErr(w, ErrNoGroup)
				return
			}
			// An old app cannot decode a later kind: it gets the cli and web devices only when it asks.
			if c, _ := server.CallerFrom(r.Context()); !c.IsDaemon() && r.URL.Query().Get("devices") != "all" {
				g.Devices = slices.DeleteFunc(g.Devices, func(d wire.GroupDevice) bool { return d.Kind == wire.DeviceCLI || d.Kind == wire.DeviceWeb })
			}
			server.WriteJSON(w, http.StatusOK, g)
		}},
		{Pattern: "POST /v1/group/leave", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, found := server.CallerFrom(r.Context())
			if !found || c.Loopback {
				writeErr(w, ErrNotFound)
				return
			}
			reply(w, ok, s.LeaveDevice(r.Context(), c.DeviceID, server.WhoCalls(r, s.store.Self().Machine)))
		}},
		{Pattern: "POST /v1/group/poke", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, isDaemon := daemonCaller(r)
			if !isDaemon {
				server.WriteError(w, http.StatusForbidden, errDaemonOnly.Error())
				return
			}
			select {
			case s.pokes <- poke{c.Machine, c.Addr}:
			default:
			}
			server.WriteJSON(w, http.StatusOK, ok)
		}},
		{Pattern: "POST /v1/group/rekey", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, isDaemon := daemonCaller(r)
			if !isDaemon {
				server.WriteError(w, http.StatusForbidden, errDaemonOnly.Error())
				return
			}
			var in rekeyBody
			if err := readJSON(r, &in); err != nil {
				writeErr(w, err)
				return
			}
			reply(w, ok, s.store.TakeRekey(c.Machine, in.Secret))
		}},
		{Pattern: "POST /v1/group/renew", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, found := server.CallerFrom(r.Context())
			if !found || c.Loopback {
				writeErr(w, ErrNotFound)
				return
			}
			cred, err := s.store.Credential(c.DeviceID)
			reply(w, cred, err)
		}},
		{Pattern: "POST /v1/group/devices", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Name string          `json:"name"`
				Kind wire.DeviceKind `json:"kind"`
			}
			if err := readJSON(r, &in); err != nil {
				writeErr(w, err)
				return
			}
			if in.Kind != "" && in.Kind != wire.DeviceApp {
				writeErr(w, ErrBadInput)
				return
			}
			cred, err := s.store.Issue(wire.GroupDevice{Name: in.Name, Kind: wire.DeviceApp})
			reply(w, cred, err)
		}},
		{Pattern: "DELETE /v1/group/members/{machine}", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			reply(w, ok, s.store.Remove(r.PathValue("machine")))
		}},
		{Pattern: "DELETE /v1/group/devices/{id}", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			d, known := s.store.Device(id)
			// Remove takes a machine name too, so a paired browser names a browser.
			if c, _ := server.CallerFrom(r.Context()); c.IsWeb() && !c.Loopback && (!known || d.Kind != wire.DeviceWeb) {
				server.WriteError(w, http.StatusForbidden, "A paired browser removes only a browser.")
				return
			}
			err := s.store.Remove(id)
			if err == nil && known {
				s.revoked(r.Context(), d, "remove", server.WhoCalls(r, s.store.Self().Machine))
			}
			reply(w, ok, err)
		}},
		{Pattern: "POST /v1/group/home", Access: server.HostOnly, Handle: s.moveHome},
		{Pattern: "POST /v1/group/take-home", Access: server.Member, Handle: func(w http.ResponseWriter, r *http.Request) {
			c, isDaemon := daemonCaller(r)
			g, _ := s.store.Snapshot()
			if !isDaemon || c.Machine != g.Home {
				server.WriteError(w, http.StatusForbidden, errHomeDaemon.Error())
				return
			}
			out, err := s.takeHome(r.Context(), s.store.Self().Machine, false)
			switch {
			case server.Conflict.Of(err):
				server.Fail(w, err)
				return
			case err != nil:
				server.WriteError(w, http.StatusBadGateway, err.Error())
				return
			}
			server.WriteJSON(w, http.StatusOK, out)
		}},
		{Pattern: "POST /v1/group/recover-home", Access: server.HostOnly, Handle: s.recoverHome},
		{Pattern: "POST /v1/group/rotate", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			reply(w, ok, s.store.Rotate())
		}},
		{Pattern: "GET /v1/group/peers", Access: server.HostOnly, Handle: func(w http.ResponseWriter, r *http.Request) {
			if s.tailnet == nil {
				server.WriteJSON(w, http.StatusOK, []wire.DaemonInfo{})
				return
			}
			peers, err := s.tailnet(r.Context())
			if errors.Is(err, server.ErrTailscaleDown) {
				server.WriteError(w, http.StatusServiceUnavailable, err.Error())
				return
			}
			if err != nil {
				server.WriteError(w, http.StatusServiceUnavailable, "tailscale: "+err.Error())
				return
			}
			server.WriteJSON(w, http.StatusOK, s.Discover(r.Context(), peers))
		}},
	}
}
