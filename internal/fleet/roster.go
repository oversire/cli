// The "My machines" group has the roster, the group secret, the device credentials,
// the join flows and the roster sync between members.

package fleet

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
)

const (
	// DefaultName is the name of a new group.
	DefaultName = "My machines"
	// TombstoneTTL is the time that a removed machine stays in Removed.
	memberTombstoneTTL = 90 * 24 * time.Hour
	// RotateGrace is the time that the old secret stays valid after a rotate.
	RotateGrace = time.Hour

	tokenPrefix   = "osd1."
	secretAccount = "group"
	keySize       = 32
)

// Errors of the group (internal/fleet).
// Times of DeviceSeen.
const (
	seenEvery = time.Minute     // the smallest step of a device LastSeen
	seenSave  = 5 * time.Minute // the smallest time between two writes of group.json for LastSeen only
	offMisses = 2               // the pulls with no answer after which a machine is off
	offAfter  = 2 * seenSave    // a member with a LastSeen this much older than the newest one was off
)

// Secrets keeps the group secret (secret.Store). The value goes to child processes on stdin only.
type Secrets interface {
	Set(ctx context.Context, account, value string) error
	Get(ctx context.Context, account string) (string, error)
	Delete(ctx context.Context, account string)
}

// stored is the content of group.json. The keys are not in it.
type stored struct {
	Group
	Self      string     `json:"self,omitempty"`
	PrevUntil *time.Time `json:"prevUntil,omitempty"`
	Rekeying  bool       `json:"rekeying,omitempty"`
}

// Roster holds the group of this machine.
type Roster struct {
	Log *slog.Logger

	path    string
	calls   peerClient // of Call
	secrets Secrets
	clock   func() time.Time

	mu        sync.Mutex
	onChange  []func()
	g         *Group
	self      GroupMember
	key       []byte
	prev      []byte // the secret before the last rotate, valid until prevUntil
	prevUntil time.Time
	rekeying  bool           // this machine rotated and pushes the new secret to the members
	pushed    string         // the last secret that a push gave to each other member
	seenSaved time.Time      // the last write of group.json by DeviceSeen
	misses    map[string]int // the pulls with no answer, by machine, since its last sign of life

	revoked chan string
	changed chan struct{}
}

// NewRoster makes the roster for path (group.json). remote sends the calls of Call.
func NewRoster(path string, secrets Secrets, remote Remote, clock func() time.Time) *Roster {
	if clock == nil {
		clock = time.Now
	}
	return &Roster{Log: slog.Default(), calls: peerClient{remote: remote}, path: path, secrets: secrets, clock: clock, misses: map[string]int{},
		revoked: make(chan string, 64), changed: make(chan struct{}, 1)}
}

// OnChange adds fn, which runs after each change of the group, also after a merge. The functions run in the order of
// the calls, with the roster lock held, so fn must not call the roster.
func (s *Roster) OnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange = append(s.onChange, fn)
}

func (s *Roster) notifyLocked() {
	for _, fn := range s.onChange {
		fn()
	}
}

// SelfName gives the machine name of this machine in the group file at path, or "" with no group.
func SelfName(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var st stored
	if json.Unmarshal(b, &st) != nil {
		return ""
	}
	return st.Self
}

// Load reads group.json and the secret. A group without its secret is not loaded.
func (s *Roster) Load() error {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var st stored
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("group: read %s: %w", s.path, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	v, err := s.secrets.Get(ctx, secretAccount)
	if err != nil {
		return nil
	}
	key, prev, err := decodeKeys(v)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g := normalize(st.Group, s.clock())
	s.g, s.key, s.prev, s.rekeying = &g, key, prev, st.Rekeying
	s.missBeforeStart()
	if st.PrevUntil != nil {
		s.prevUntil = *st.PrevUntil
	}
	if st.Self != "" {
		for _, m := range g.Members {
			if m.Machine == st.Self {
				s.self = m
			}
		}
	}
	return nil
}

// missBeforeStart counts each member that was off when group.json was written as off now, until its first sign of
// life. Its LastSeen is much older than the newest one in the file. The clock does not count: this machine can be off
// for days. The caller holds the lock.
func (s *Roster) missBeforeStart() {
	var newest *time.Time
	for _, m := range s.g.Members {
		newest = later(newest, m.LastSeen)
	}
	for _, d := range s.g.Devices {
		newest = later(newest, d.LastSeen)
	}
	for _, m := range s.g.Members {
		if m.LastSeen != nil && newest.Sub(*m.LastSeen) > offAfter {
			s.misses[m.Machine] = offMisses
		}
	}
}

// EnsureCreated makes a group of one when there is no group: a new secret, home is this machine, and self is the first member.
// With a group, it updates the self entry when its addresses changed.
func (s *Roster) EnsureCreated(self GroupMember) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureLocked(self)
}

func (s *Roster) ensureLocked(self GroupMember) error {
	now := s.clock()
	if self.JoinedAt.IsZero() {
		self.JoinedAt = now
	}
	before := s.self.Machine
	self.Addrs = orderAddrs(self.Addrs)
	s.self = self
	if s.g != nil {
		i := slices.IndexFunc(s.g.Members, func(m GroupMember) bool { return m.Machine == self.Machine })
		if i < 0 {
			// The group does not have this machine any more: start a new group of one.
			s.Log.Warn("group: this machine is not in the group; it starts a new group, so the other machines must join again",
				"group", s.g.ID, "machine", self.Machine, "before", before)
			s.dropLocked()
			return s.ensureLocked(self)
		}
		old := s.g.Members[i]
		self.JoinedAt, self.LastSeen = old.JoinedAt, old.LastSeen
		s.self = self
		if !sameMember(old, self) {
			s.g.Members[i] = self
			return s.commitLocked(true)
		}
		if s.selfDeviceLocked() == "" {
			s.addDeviceLocked(GroupDevice{Name: daemonName(self.Machine), Kind: DeviceDaemon, Machine: self.Machine})
			return s.commitLocked(true)
		}
		return nil
	}
	key := make([]byte, keySize)
	rand.Read(key)
	id := make([]byte, 8)
	rand.Read(id)
	g := Group{ID: hex.EncodeToString(id), Name: DefaultName, Home: self.Machine, Members: []GroupMember{self}}
	s.g, s.key, s.prev, s.prevUntil, s.rekeying = &g, key, nil, time.Time{}, false
	s.addDeviceLocked(GroupDevice{Name: daemonName(self.Machine), Kind: DeviceDaemon, Machine: self.Machine})
	s.Log.Info("group: new group of one", "group", g.ID, "machine", self.Machine)
	if err := s.saveKeysLocked(); err != nil {
		s.g, s.key = nil, nil
		return err
	}
	return s.commitLocked(true)
}

// orderAddrs puts the IPv4 addresses first, then the others. Each part keeps its order.
func orderAddrs(addrs []string) []string {
	out := slices.Clone(addrs)
	slices.SortStableFunc(out, func(a, b string) int {
		return cmp.Compare(isIPv4(b), isIPv4(a))
	})
	return out
}

func isIPv4(s string) int {
	if a, err := netip.ParseAddr(s); err == nil && a.Unmap().Is4() {
		return 1
	}
	return 0
}

// SetSelfAddrs sets the addresses of this machine in its member entry. changed is true when the list differs:
// the version then goes up, and the syncer pokes the members. Only a member writes its own addresses.
func (s *Roster) SetSelfAddrs(addrs []string) (changed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	addrs = orderAddrs(addrs)
	if s.g == nil || len(addrs) == 0 {
		return false, nil
	}
	i := slices.IndexFunc(s.g.Members, func(m GroupMember) bool { return m.Machine == s.self.Machine })
	if i < 0 || slices.Equal(s.g.Members[i].Addrs, addrs) {
		return false, nil
	}
	s.self.Addrs = addrs
	s.g.Members[i].Addrs = addrs
	return true, s.commitLocked(true)
}

// Snapshot gives a copy of the group. ok is false before the group exists.
func (s *Roster) Snapshot() (Group, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return Group{}, false
	}
	return clone(*s.g), true
}

// Info gives the group id and the home machine for DaemonInfo. Both are empty before the group exists.
func (s *Roster) Info() (id, home string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return "", ""
	}
	return s.g.ID, s.g.Home
}

// Self gives the member entry of this machine.
func (s *Roster) Self() GroupMember {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.self
}

// HomeEndpoint gives the base URL of the home daemon and the token to call it (server.OutboxHome).
// self is true when this machine is home, has no group, or the cloud holds the group.
func (s *Roster) HomeEndpoint() (base, token string, self bool) {
	if g, ok := s.Snapshot(); ok && g.Cloud != nil {
		return "", "", true
	}
	return s.MirrorHome()
}

// MirrorHome is HomeEndpoint for the CI routes. The mirror home is g.Home also when the group has a cloud.
// self is true when this machine is home, has no group, or has no route to home.
func (s *Roster) MirrorHome() (base, token string, self bool) {
	g, ok := s.Snapshot()
	me := s.Self().Machine
	if !ok || g.Home == "" || g.Home == me {
		return "", "", true
	}
	for _, m := range g.Members {
		if m.Machine == g.Home {
			t := s.Tokens()
			if len(t) == 0 {
				return "", "", true
			}
			return memberURL(m.Addrs, m.Host, m.Port), t[0], false
		}
	}
	return "", "", true
}

// MemberEndpoint gives the base URL of another member and the token to call it, by the rule of MirrorHome.
// ok is false for this machine, an unknown machine, or when this machine has no token.
func (s *Roster) MemberEndpoint(machine string) (base, token string, ok bool) {
	g, found := s.Snapshot()
	if !found || machine == "" || machine == s.Self().Machine {
		return "", "", false
	}
	t := s.Tokens()
	if len(t) == 0 {
		return "", "", false
	}
	for _, m := range g.Members {
		if m.Machine == machine {
			return memberURL(m.Addrs, m.Host, m.Port), t[0], true
		}
	}
	return "", "", false
}

// Members gives the members of the group, or nil before the group exists.
func (s *Roster) Members() []GroupMember {
	g, ok := s.Snapshot()
	if !ok {
		return nil
	}
	return g.Members
}

// Alone tells if this machine has no group, or a group of one.
func (s *Roster) Alone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.g == nil || len(s.g.Members) <= 1
}

// Revoked gives device ids when they are revoked, so that the server closes their sockets.
func (s *Roster) Revoked() <-chan string { return s.revoked }

// Changed gets a value after a local change. The syncer then pokes the members.
func (s *Roster) Changed() <-chan struct{} { return s.changed }

// Merge takes the roster of the member from. See the merge rules in merge.
func (s *Roster) Merge(from string, remote Group) (changed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return false, ErrNoGroup
	}
	if remote.ID != s.g.ID {
		return false, ErrOtherGroup
	}
	now := s.clock()
	out := merge(*s.g, remote, from, s.self.Machine, now)
	if !slices.ContainsFunc(out.Members, func(m GroupMember) bool { return m.Machine == s.self.Machine }) {
		return false, ErrRemoved
	}
	if equal(out, *s.g) {
		return false, nil
	}
	fresh := newRevoked(s.g.Revoked, out.Revoked)
	s.g = &out
	if err := s.saveLocked(); err != nil {
		return true, err
	}
	for _, id := range fresh {
		s.sendRevoked(id)
	}
	s.notifyLocked()
	return true, nil
}

// Seen sets the last time that a pull from machine worked. It does not change the version.
func (s *Roster) Seen(machine string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return
	}
	delete(s.misses, machine)
	now := s.clock().UTC()
	for i := range s.g.Members {
		if s.g.Members[i].Machine == machine {
			s.g.Members[i].LastSeen = &now
		}
	}
}

// missed counts a pull from machine that got no answer.
func (s *Roster) missed(machine string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.misses[machine]++
}

// off tells that the last pulls from machine got no answer. One pull can fail on a slow network.
func (s *Roster) off(machine string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.misses[machine] >= offMisses
}

// DeviceSeen sets the LastSeen of a device after a call with its credential. The time moves in steps of one minute.
// It writes group.json at most each five minutes. The version does not change and no one gets a notice.
func (s *Roster) DeviceSeen(deviceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return
	}
	i := slices.IndexFunc(s.g.Devices, func(d GroupDevice) bool { return d.DeviceID == deviceID })
	if i < 0 {
		return
	}
	delete(s.misses, s.g.Devices[i].Machine)
	now := s.clock().UTC()
	if last := s.g.Devices[i].LastSeen; last != nil && now.Sub(*last) < seenEvery {
		return
	}
	s.g.Devices[i].LastSeen = &now
	if now.Sub(s.seenSaved) < seenSave {
		return
	}
	s.seenSaved = now
	if err := s.saveLocked(); err != nil {
		s.Log.Warn("group: save the last seen time", "err", err)
	}
}

// Leave revokes the app or CLI device of its own credential. A daemon cannot leave this way.
func (s *Roster) Leave(deviceID string) (GroupDevice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return GroupDevice{}, ErrNoGroup
	}
	i := slices.IndexFunc(s.g.Devices, func(d GroupDevice) bool { return d.DeviceID == deviceID })
	if i < 0 || deviceID == "" {
		return GroupDevice{}, ErrNotFound
	}
	d := s.g.Devices[i]
	if d.Kind == DeviceDaemon {
		return GroupDevice{}, ErrDaemonLeave
	}
	s.revokeLocked(d.DeviceID)
	return d, s.commitLocked(true)
}

// Device gives the active device with the id.
func (s *Roster) Device(deviceID string) (GroupDevice, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return GroupDevice{}, false
	}
	i := slices.IndexFunc(s.g.Devices, func(d GroupDevice) bool { return d.DeviceID == deviceID })
	if i < 0 {
		return GroupDevice{}, false
	}
	return s.g.Devices[i], true
}

// Issue adds a device and gives its credential. An active device with the same kind, machine and name gets its credential again.
func (s *Roster) Issue(d GroupDevice) (DeviceCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return DeviceCredential{}, ErrNoGroup
	}
	if d.Machine == "" {
		d.Machine = s.self.Machine
	}
	if d.Kind == "" {
		d.Kind = DeviceApp
	}
	if d.Name == "" {
		d.Name = appName(d.Machine)
	}
	dev, added := s.addDeviceLocked(d)
	if added {
		if err := s.commitLocked(true); err != nil {
			return DeviceCredential{}, err
		}
	}
	return DeviceCredential{DeviceID: dev.DeviceID, Token: s.tokenLocked(dev, s.key)}, nil
}

// AddWeb adds the roster row of a paired browser. Each pair makes a new row: two browsers can have one name.
func (s *Roster) AddWeb(name string) (GroupDevice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return GroupDevice{}, ErrNoGroup
	}
	d := s.newDeviceLocked(GroupDevice{Name: name, Kind: DeviceWeb, Machine: webMachine})
	return d, s.commitLocked(true)
}

// Credential gives the current credential of an active device. A paired browser has none.
func (s *Roster) Credential(deviceID string) (DeviceCredential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return DeviceCredential{}, ErrNoGroup
	}
	for _, d := range s.g.Devices {
		if d.DeviceID == deviceID && d.Kind != DeviceWeb {
			return DeviceCredential{DeviceID: d.DeviceID, Token: s.tokenLocked(d, s.key)}, nil
		}
	}
	return DeviceCredential{}, ErrNotFound
}

// Tokens gives the credentials of this daemon to call other members: first the one that all members accept.
// During a rotate, the first one uses the old secret.
func (s *Roster) Tokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.selfDeviceLocked()
	if id == "" {
		return nil
	}
	i := slices.IndexFunc(s.g.Devices, func(d GroupDevice) bool { return d.DeviceID == id })
	d := s.g.Devices[i]
	cur := s.tokenLocked(d, s.key)
	if s.prev != nil && s.clock().Before(s.prevUntil) {
		return []string{s.tokenLocked(d, s.prev), cur}
	}
	return []string{cur}
}

// Admit adds the machine, app or CLI of r and gives the join result. Only a daemon becomes a member and gets the secret.
func (s *Roster) Admit(r JoinRequest) (JoinResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return JoinResult{}, ErrNoGroup
	}
	if r.Machine == "" {
		return JoinResult{}, errors.New("group: the request has no machine")
	}
	kind := r.Kind
	if kind == "" {
		kind = DeviceDaemon
	}
	if !knownKind(kind) {
		return JoinResult{}, ErrBadInput
	}
	name := appName(r.Machine)
	if kind == DeviceCLI {
		name = cliName(r.Machine)
	}
	if kind == DeviceDaemon {
		if r.Machine == s.self.Machine {
			return JoinResult{}, errors.New("group: the machine has the same name as this machine")
		}
		name = daemonName(r.Machine)
		m := GroupMember{Machine: r.Machine, Host: r.Host, Addrs: r.Addrs, Port: r.Port, Roles: r.Roles, JoinedAt: s.clock().UTC()}
		if m.Host == "" {
			m.Host = r.Machine
		}
		s.g.Members = slices.DeleteFunc(s.g.Members, func(x GroupMember) bool { return x.Machine == r.Machine })
		s.g.Members = append(s.g.Members, m)
	}
	dev, _ := s.addDeviceLocked(GroupDevice{Name: name, Kind: kind, Machine: r.Machine})
	if err := s.commitLocked(true); err != nil {
		return JoinResult{}, err
	}
	res := JoinResult{Group: clone(*s.g), Credential: DeviceCredential{DeviceID: dev.DeviceID, Token: s.tokenLocked(dev, s.key)}}
	if kind == DeviceDaemon {
		res.Secret = base64.StdEncoding.EncodeToString(s.key)
	}
	return res, nil
}

// Adopt replaces the group of this machine with the group of a join result, and adds self as a member.
func (s *Roster) Adopt(res JoinResult) error {
	key, err := base64.StdEncoding.DecodeString(res.Secret)
	if err != nil || len(key) != keySize {
		return errors.New("group: the join result has no valid secret")
	}
	if res.Group.ID == "" {
		return errors.New("group: the join result has no group")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, oldKey := s.g, s.key
	g := normalize(clone(res.Group), s.clock())
	s.g, s.key, s.prev, s.prevUntil, s.rekeying = &g, key, nil, time.Time{}, false
	self := s.self
	self.JoinedAt = s.clock().UTC()
	if i := slices.IndexFunc(g.Members, func(m GroupMember) bool { return m.Machine == self.Machine }); i >= 0 {
		self.JoinedAt = g.Members[i].JoinedAt
		g.Members[i] = self
	} else {
		g.Members = append(g.Members, self)
	}
	s.self = self
	if err := s.saveKeysLocked(); err != nil {
		s.g, s.key = old, oldKey
		return err
	}
	return s.commitLocked(true)
}

// Reset deletes the group and the secret, and makes a new group of one.
func (s *Roster) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropLocked()
	self := s.self
	self.JoinedAt, self.LastSeen = time.Time{}, nil
	return s.ensureLocked(self)
}

func (s *Roster) dropLocked() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.secrets.Delete(ctx, secretAccount)
	_ = os.Remove(s.path)
	s.g, s.key, s.prev, s.prevUntil, s.rekeying = nil, nil, nil, time.Time{}, false
}

// Remove removes a machine (a tombstone, and its devices are revoked) or one device.
func (s *Roster) Remove(machineOrDevice string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return ErrNoGroup
	}
	now := s.clock().UTC()
	machine := ""
	if slices.ContainsFunc(s.g.Members, func(m GroupMember) bool { return m.Machine == machineOrDevice }) {
		machine = machineOrDevice
	} else if i := slices.IndexFunc(s.g.Devices, func(d GroupDevice) bool { return d.DeviceID == machineOrDevice }); i >= 0 {
		d := s.g.Devices[i]
		if d.Kind == DeviceDaemon && slices.ContainsFunc(s.g.Members, func(m GroupMember) bool { return m.Machine == d.Machine }) {
			machine = d.Machine
		} else {
			s.revokeLocked(d.DeviceID)
		}
	} else {
		return ErrNotFound
	}
	if machine != "" {
		if machine == s.self.Machine {
			return ErrSelf
		}
		s.g.Removed = slices.DeleteFunc(s.g.Removed, func(r RemovedMember) bool { return r.Machine == machine })
		s.g.Removed = append(s.g.Removed, RemovedMember{Machine: machine, At: now})
		s.g.Members = slices.DeleteFunc(s.g.Members, func(m GroupMember) bool { return m.Machine == machine })
		for _, d := range slices.Clone(s.g.Devices) {
			if d.Machine == machine {
				s.revokeLocked(d.DeviceID)
			}
		}
		if s.g.Home == machine {
			s.g.Home = s.self.Machine
		}
	}
	return s.commitLocked(true)
}

// SetHome moves home to a member. A change of the home increases homeEpoch, so the roster fences an old home.
// A call for the current home changes nothing.
func (s *Roster) SetHome(machine string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return ErrNoGroup
	}
	if !slices.ContainsFunc(s.g.Members, func(m GroupMember) bool { return m.Machine == machine }) {
		return ErrNotFound
	}
	if s.g.Home == machine {
		return nil
	}
	s.g.Home, s.g.HomeEpoch = machine, s.g.HomeEpoch+1
	return s.commitLocked(true)
}

// RecoverHome makes to the home in place of from. from must be the home and to a member. The homeEpoch goes up.
func (s *Roster) RecoverHome(from, to string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return ErrNoGroup
	}
	if s.g.Home != from {
		return fmt.Errorf("%w: %s is the home", ErrNotHome, s.g.Home)
	}
	if !slices.ContainsFunc(s.g.Members, func(m GroupMember) bool { return m.Machine == to }) {
		return ErrNotFound
	}
	s.g.Home, s.g.HomeEpoch = to, s.g.HomeEpoch+1
	return s.commitLocked(true)
}

// Rotate makes a new secret. The old secret stays valid for RotateGrace, while the syncer pushes the new one to the members.
// All devices get new credentials: a client gets its new one through POST /v1/group/devices or /v1/group/renew.
func (s *Roster) Rotate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return ErrNoGroup
	}
	key := make([]byte, keySize)
	rand.Read(key)
	s.prev, s.key = s.key, key
	s.prevUntil = s.clock().Add(RotateGrace)
	s.rekeying = len(s.g.Members) > 1
	if err := s.saveKeysLocked(); err != nil {
		s.key, s.prev = s.prev, nil
		return err
	}
	return s.commitLocked(true)
}

// Rekey gives the secret to push to the members while this machine rotates. ok is false after the grace time.
func (s *Roster) Rekey() (secret string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.rekeying || s.g == nil {
		return "", false
	}
	if !s.clock().Before(s.prevUntil) {
		s.rekeying = false
		_ = s.saveLocked()
		return "", false
	}
	return base64.StdEncoding.EncodeToString(s.key), true
}

// Pushed tells that a push of secret reached each other member.
func (s *Roster) Pushed(secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pushed = secret
}

// TakeRekey takes the new secret that the member from pushed after its rotate. token is the credential of its call.
func (s *Roster) TakeRekey(from, token, secret string) error {
	key, err := base64.StdEncoding.DecodeString(secret)
	if err != nil || len(key) != keySize {
		return errors.New("group: the secret is not valid")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil {
		return ErrNoGroup
	}
	if hmac.Equal(key, s.key) {
		return nil
	}
	// While this machine rekeys, a rotate of a machine with a higher name is refused: the two ran at the same time.
	// It is not when the caller signs with the current secret, so it rotated after it took that one, and each other
	// member has that one too.
	successor := signedBy(s.key, token) && s.pushed == base64.StdEncoding.EncodeToString(s.key)
	if s.rekeying && from > s.self.Machine && !successor {
		return ErrConflict
	}
	old, prev, until := s.key, s.prev, s.prevUntil
	s.key, s.rekeying = key, false
	// A sender signs with its previous secret first. When that is also the previous one here, the sender never had the
	// current one: two machines rotated, and the current one lost. The secret before it stays.
	if !s.clock().Before(s.prevUntil) || !signedBy(s.prev, token) {
		s.prev, s.prevUntil = old, s.clock().Add(RotateGrace)
	}
	if err := s.saveKeysLocked(); err != nil {
		s.key, s.prev, s.prevUntil = old, prev, until
		return err
	}
	s.notifyLocked()
	return s.saveLocked()
}

// Verify checks a credential: the HMAC, the group id, a revoked device and a removed machine. It gives the device
// of the credential, with the name of the roster.
func (s *Roster) Verify(token string) (GroupDevice, bool) {
	body, sum, p, ok := parseToken(token)
	if !ok {
		return GroupDevice{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil || s.key == nil {
		return GroupDevice{}, false
	}
	if !s.signedLocked(body, sum) || p.G != s.g.ID || slices.Contains(s.g.Revoked, p.D) {
		return GroupDevice{}, false
	}
	for _, r := range s.g.Removed {
		if r.Machine == p.M && r.At.Unix() >= p.Iat {
			return GroupDevice{}, false
		}
	}
	// A paired browser has a session on the home, never a group credential.
	if p.K == string(DeviceWeb) {
		return GroupDevice{}, false
	}
	c := GroupDevice{DeviceID: p.D, Kind: DeviceKind(p.K), Machine: p.M}
	for _, d := range s.g.Devices {
		if d.DeviceID == p.D {
			if d.Kind == DeviceWeb {
				return GroupDevice{}, false
			}
			c.Name = d.Name
		}
	}
	return c, true
}

// parseToken splits a credential. It does not check the signature.
func parseToken(token string) (body string, sum []byte, p payload, ok bool) {
	rest, ok := strings.CutPrefix(token, tokenPrefix)
	if !ok {
		return "", nil, payload{}, false
	}
	body, mac, ok := strings.Cut(rest, ".")
	if !ok {
		return "", nil, payload{}, false
	}
	sum, err := base64.RawURLEncoding.DecodeString(mac)
	if err != nil {
		return "", nil, payload{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", nil, payload{}, false
	}
	if json.Unmarshal(raw, &p) != nil {
		return "", nil, payload{}, false
	}
	return body, sum, p, true
}

// signedLocked tells if sum is the HMAC of body with the key, or with the key before it until prevUntil.
func (s *Roster) signedLocked(body string, sum []byte) bool {
	good := hmac.Equal(sum, sign(s.key, body))
	if s.prev != nil && s.clock().Before(s.prevUntil) {
		good = hmac.Equal(sum, sign(s.prev, body)) || good
	}
	return good
}

// signedBy is true when key signed token. A nil key signed nothing.
func signedBy(key []byte, token string) bool {
	body, sum, _, ok := parseToken(token)
	return ok && key != nil && hmac.Equal(sum, sign(key, body))
}

// payload is the JSON part of a credential.
type payload struct {
	G   string `json:"g"`
	D   string `json:"d"`
	K   string `json:"k"`
	M   string `json:"m"`
	Iat int64  `json:"iat"`
}

func sign(key []byte, body string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(tokenPrefix + body))
	return h.Sum(nil)
}

// tokenLocked makes the credential of d. The same device and key always give the same token.
func (s *Roster) tokenLocked(d GroupDevice, key []byte) string {
	b, _ := json.Marshal(payload{G: s.g.ID, D: d.DeviceID, K: string(d.Kind), M: d.Machine, Iat: d.IssuedAt.Unix()})
	body := base64.RawURLEncoding.EncodeToString(b)
	return tokenPrefix + body + "." + base64.RawURLEncoding.EncodeToString(sign(key, body))
}

// SelfDevice gives the device id of the daemon credential of this machine. It is empty before the group exists.
func (s *Roster) SelfDevice() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.selfDeviceLocked()
}

func (s *Roster) selfDeviceLocked() string {
	if s.g == nil {
		return ""
	}
	for _, d := range s.g.Devices {
		if d.Kind == DeviceDaemon && d.Machine == s.self.Machine {
			return d.DeviceID
		}
	}
	return ""
}

// addDeviceLocked adds d, or gives the active device with the same kind, machine and name.
func (s *Roster) addDeviceLocked(d GroupDevice) (GroupDevice, bool) {
	for _, x := range s.g.Devices {
		if x.Kind == d.Kind && x.Machine == d.Machine && x.Name == d.Name {
			return x, false
		}
	}
	return s.newDeviceLocked(d), true
}

// newDeviceLocked adds d with a new id.
func (s *Roster) newDeviceLocked(d GroupDevice) GroupDevice {
	id := make([]byte, 8)
	rand.Read(id)
	d.DeviceID = strings.ToUpper(hex.EncodeToString(id))
	d.IssuedBy = s.self.Machine
	d.IssuedAt = s.clock().UTC().Truncate(time.Second)
	s.g.Devices = append(s.g.Devices, d)
	return d
}

func (s *Roster) revokeLocked(id string) {
	s.g.Devices = slices.DeleteFunc(s.g.Devices, func(d GroupDevice) bool { return d.DeviceID == id })
	if !slices.Contains(s.g.Revoked, id) {
		s.g.Revoked = append(s.g.Revoked, id)
		s.sendRevoked(id)
	}
}

func (s *Roster) sendRevoked(id string) {
	select {
	case s.revoked <- id:
	default:
	}
}

// commitLocked increases the version, saves, and tells the server and the syncer.
func (s *Roster) commitLocked(local bool) error {
	g := normalize(*s.g, s.clock())
	g.Version++
	s.g = &g
	if err := s.saveLocked(); err != nil {
		return err
	}
	s.notifyLocked()
	if local {
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
	return nil
}

func (s *Roster) saveLocked() error {
	st := stored{Group: *s.g, Self: s.self.Machine, Rekeying: s.rekeying}
	if s.prev != nil {
		t := s.prevUntil
		st.PrevUntil = &t
	}
	return config.WriteJSON(s.path, st)
}

// saveKeysLocked writes the secret and the old secret in one value: "<cur>" or "<cur>,<prev>".
func (s *Roster) saveKeysLocked() error {
	v := base64.StdEncoding.EncodeToString(s.key)
	if s.prev != nil {
		v += "," + base64.StdEncoding.EncodeToString(s.prev)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.secrets.Set(ctx, secretAccount, v); err != nil {
		return fmt.Errorf("group: store the secret: %w", err)
	}
	return nil
}

func decodeKeys(v string) (key, prev []byte, err error) {
	cur, old, _ := strings.Cut(strings.TrimSpace(v), ",")
	if key, err = base64.StdEncoding.DecodeString(cur); err != nil || len(key) != keySize {
		return nil, nil, errors.New("group: the secret is not valid")
	}
	if old != "" {
		if prev, err = base64.StdEncoding.DecodeString(old); err != nil || len(prev) != keySize {
			prev = nil
		}
	}
	return key, prev, nil
}

func daemonName(machine string) string { return "oversire on " + machine }
func appName(machine string) string    { return "OverSire on " + machine }
func cliName(machine string) string    { return "oversire CLI on " + machine }

// webMachine is the machine of each paired browser.
const webMachine = "browser"

// knownKind is true for the device kinds that can join: daemon, app and cli.
func knownKind(k DeviceKind) bool {
	return k == DeviceDaemon || k == DeviceApp || k == DeviceCLI
}

// Role gives the role of a machine in the group: home, worker or client. The home is g.Home. A worker is another
// member. A client is a machine with an app or a CLI device and no member. A machine that is not in the group gives "".
func Role(g Group, machine string) string {
	is := func(m GroupMember) bool { return m.Machine == machine }
	hasDevice := func(d GroupDevice) bool {
		return d.Machine == machine && (d.Kind == DeviceApp || d.Kind == DeviceCLI)
	}
	switch {
	case machine == "":
		return ""
	case machine == g.Home:
		return "home"
	case slices.ContainsFunc(g.Members, is):
		return "worker"
	case slices.ContainsFunc(g.Devices, hasDevice):
		return "client"
	}
	return ""
}

func newRevoked(old, now []string) []string {
	var out []string
	for _, id := range now {
		if !slices.Contains(old, id) {
			out = append(out, id)
		}
	}
	return out
}
