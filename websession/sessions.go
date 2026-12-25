// Package websession keeps the paired browsers of the home daemon: pairing codes, session tokens and their
// access (OVERSIRE-1193). The roster of the group holds the browsers. This package holds what the roster must
// not: the hash of each token and its access.
package websession

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

const (
	tokenPrefix = "osw1." // a session token is not a group credential (osd1.)
	codeLife    = 5 * time.Minute
	maxWrong    = 5                   // wrong codes that end the open code
	idleLimit   = 90 * 24 * time.Hour // a session with no use ends
)

var (
	errBadCode  = errors.New("websession: the code is wrong or old")
	errNotHome  = errors.New("websession: this machine is not the home")
	errNotFound = errors.New("websession: this machine has no session for that browser")
	errAccess   = errors.New(`websession: access is "answer" or "full"`)
)

// Roster is the group as this package uses it: group.Store, group.Joins and group.Syncer together.
type Roster interface {
	Info() (id, home string)
	Self() wire.GroupMember
	Snapshot() (wire.Group, bool)
	Device(id string) (wire.GroupDevice, bool)
	MemberEndpoint(machine string) (base, token string, ok bool)
	AddBrowser(ctx context.Context, name string, a wire.WebAccess, who server.Who) (wire.GroupDevice, error)
	LeaveDevice(ctx context.Context, id string, who server.Who) error
	AccessChanged(ctx context.Context, d wire.GroupDevice, a wire.WebAccess, who server.Who)
	Limited(http.HandlerFunc) http.HandlerFunc
}

type session struct {
	Device string         `json:"device"`
	Hash   string         `json:"sha256"`
	Access wire.WebAccess `json:"access"`
}

type file struct {
	Sessions []session `json:"sessions"`
}

// Sessions is the pairing code and the sessions of the paired browsers. It is a server.Browsers.
type Sessions struct {
	path   string
	roster Roster
	srv    *server.Server // holds the sockets of the browsers
	now    func() time.Time

	mu      sync.Mutex
	list    []session
	code    string
	expires time.Time
	wrong   int
}

// New reads the sessions of the file path. A file that cannot be read gives no session.
func New(path string, roster Roster, srv *server.Server, now func() time.Time) *Sessions {
	s := &Sessions{path: path, roster: roster, srv: srv, now: now}
	var f file
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &f) == nil {
		s.list = f.Sessions
	}
	return s
}

// home tells if this machine is the home. Sessions work only there.
func (s *Sessions) home() bool {
	_, home := s.roster.Info()
	return home != "" && home == s.roster.Self().Machine
}

// GroupChanged closes the sockets of each browser when this machine is not the home. The store calls it while
// it holds its lock, so the question to the store runs later.
func (s *Sessions) GroupChanged() {
	go func() {
		if !s.home() {
			s.srv.DropBrowsers()
		}
	}()
}

// Verify gives the browser of a session token. It works only on the home, while the roster has the browser
// and the last use is less than idleLimit ago.
func (s *Sessions) Verify(token string) (server.Caller, bool) {
	if !strings.HasPrefix(token, tokenPrefix) || !s.home() {
		return server.Caller{}, false
	}
	want := hash(token)
	s.mu.Lock()
	i := slices.IndexFunc(s.list, func(x session) bool { return subtle.ConstantTimeCompare([]byte(x.Hash), []byte(want)) == 1 })
	var found session
	if i >= 0 {
		found = s.list[i]
	}
	s.mu.Unlock()
	if i < 0 {
		return server.Caller{}, false
	}
	d, ok := s.roster.Device(found.Device)
	if !ok || d.Kind != wire.DeviceWeb || s.idle(d) {
		return server.Caller{}, false
	}
	return server.Caller{DeviceID: d.DeviceID, Name: d.Name, Kind: string(d.Kind), Machine: d.Machine, Access: found.Access}, true
}

func (s *Sessions) idle(d wire.GroupDevice) bool {
	last := d.IssuedAt
	if d.LastSeen != nil && d.LastSeen.After(last) {
		last = *d.LastSeen
	}
	return s.now().Sub(last) >= idleLimit
}

// Code opens a new pairing code. It replaces the open one.
func (s *Sessions) Code() (wire.WebCode, error) {
	if !s.home() {
		return wire.WebCode{}, errNotHome
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return wire.WebCode{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.code, s.expires, s.wrong = fmt.Sprintf("%06d", n), s.now().Add(codeLife).UTC(), 0
	return wire.WebCode{Code: s.code, ExpiresAt: s.expires}, nil
}

// take uses the open code. A right code works one time. maxWrong wrong codes end it.
func (s *Sessions) take(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.code == "" || !s.now().Before(s.expires) {
		return false
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(s.code)) != 1 {
		if s.wrong++; s.wrong >= maxWrong {
			s.code = ""
		}
		return false
	}
	s.code = ""
	return true
}

// Pair uses the code, adds the browser to the roster and makes its session.
func (s *Sessions) Pair(ctx context.Context, code string, a wire.WebAccess, userAgent string) (string, wire.WebDevice, error) {
	if a != wire.WebAnswer && a != wire.WebFull {
		return "", wire.WebDevice{}, errAccess
	}
	if !s.home() {
		return "", wire.WebDevice{}, errNotHome
	}
	if !s.take(code) {
		return "", wire.WebDevice{}, errBadCode
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", wire.WebDevice{}, err
	}
	token := tokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	name := deviceName(userAgent)
	who := server.Who{Type: wire.ActorHuman, Via: "web@" + name}
	d, err := s.roster.AddBrowser(ctx, name, a, who)
	if err != nil {
		return "", wire.WebDevice{}, err
	}
	s.mu.Lock()
	err = s.saveLocked(append(s.list, session{Device: d.DeviceID, Hash: hash(token), Access: a}))
	s.mu.Unlock()
	if err != nil {
		return "", wire.WebDevice{}, errors.Join(err, s.roster.LeaveDevice(ctx, d.DeviceID, who))
	}
	return token, wire.WebDevice{DeviceID: d.DeviceID, Name: d.Name, Access: a, PairedAt: d.IssuedAt, Active: true}, nil
}

// saveLocked writes list without the sessions of removed browsers, then keeps it.
func (s *Sessions) saveLocked(list []session) error {
	list = slices.DeleteFunc(slices.Clone(list), func(x session) bool {
		_, ok := s.roster.Device(x.Device)
		return !ok
	})
	if err := config.WriteJSON(s.path, file{list}); err != nil {
		return err
	}
	s.list = list
	return nil
}

// SetAccess changes the access of a browser and closes its sockets.
func (s *Sessions) SetAccess(ctx context.Context, id string, a wire.WebAccess, who server.Who) error {
	if a != wire.WebAnswer && a != wire.WebFull {
		return errAccess
	}
	if !s.home() {
		return errNotHome
	}
	d, ok := s.roster.Device(id)
	if !ok || d.Kind != wire.DeviceWeb {
		return errNotFound
	}
	s.mu.Lock()
	i := slices.IndexFunc(s.list, func(x session) bool { return x.Device == id })
	if i < 0 {
		s.mu.Unlock()
		return errNotFound
	}
	if s.list[i].Access == a {
		s.mu.Unlock()
		return nil
	}
	next := slices.Clone(s.list)
	next[i].Access = a
	err := s.saveLocked(next)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.roster.AccessChanged(ctx, d, a, who)
	s.srv.Drop(id)
	return nil
}

// Devices gives each paired browser of the roster, the newest first.
func (s *Sessions) Devices() []wire.WebDevice {
	g, _ := s.roster.Snapshot()
	home := s.home()
	s.mu.Lock()
	access := map[string]wire.WebAccess{}
	for _, x := range s.list {
		access[x.Device] = x.Access
	}
	s.mu.Unlock()
	out := []wire.WebDevice{}
	for _, d := range g.Devices {
		if d.Kind != wire.DeviceWeb {
			continue
		}
		a, here := access[d.DeviceID]
		out = append(out, wire.WebDevice{DeviceID: d.DeviceID, Name: d.Name, Access: a, PairedAt: d.IssuedAt, LastSeen: d.LastSeen,
			Active: home && here && !s.idle(d)})
	}
	slices.SortFunc(out, func(a, b wire.WebDevice) int {
		return cmp.Or(b.PairedAt.Compare(a.PairedAt), cmp.Compare(a.DeviceID, b.DeviceID))
	})
	return out
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// deviceName names a browser with fixed words only. No text of the User-Agent goes into the name.
func deviceName(userAgent string) string {
	pick := func(table [][2]string) string {
		for _, row := range table {
			if strings.Contains(userAgent, row[0]) {
				return row[1]
			}
		}
		return ""
	}
	// The order matters: Edge says Chrome and Safari, Chrome says Safari, iOS says Mac OS X, Android says Linux.
	browser := cmp.Or(pick([][2]string{{"Edg/", "Edge"}, {"EdgA/", "Edge"}, {"EdgiOS/", "Edge"}, {"Firefox/", "Firefox"},
		{"FxiOS/", "Firefox"}, {"Chrome/", "Chrome"}, {"CriOS/", "Chrome"}, {"Safari/", "Safari"}}), "Browser")
	system := pick([][2]string{{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Windows", "Windows"},
		{"Macintosh", "Mac"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"}})
	if system == "" {
		return browser
	}
	return browser + " on " + system
}
