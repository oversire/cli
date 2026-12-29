// The paired browsers of the home daemon: pairing codes, session tokens and their access.

package server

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
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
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

// WebRoster is the group as the sessions of the browsers use it: fleet.Roster, fleet.Joins and fleet.Syncer together.
type WebRoster interface {
	Info() (id, home string)
	Self() fleet.GroupMember
	Snapshot() (fleet.Group, bool)
	Device(id string) (fleet.GroupDevice, bool)
	MemberEndpoint(machine string) (base, token string, ok bool)
	AddBrowser(ctx context.Context, name string, a fleet.WebAccess, who event.Actor) (fleet.GroupDevice, error)
	LeaveDevice(ctx context.Context, id string, who event.Actor) error
	AccessChanged(ctx context.Context, d fleet.GroupDevice, a fleet.WebAccess, who event.Actor)
	Allow(addr string) bool
}

type webToken struct {
	Device string          `json:"device"`
	Hash   string          `json:"sha256"`
	Access fleet.WebAccess `json:"access"`
}

// webFile is the content of web-sessions.json.
type webFile struct {
	Sessions []webToken `json:"sessions"`
}

// WebListener is the side of the listener of the daemon for browsers (Server).
type WebListener interface {
	SessionToken(r *http.Request) string
	SetWebCookie(w http.ResponseWriter, r *http.Request, token string)
	ClearWebCookie(w http.ResponseWriter, r *http.Request)
	PageURL() string
	Drop(deviceID string)
	DropBrowsers()
}

// WebSessions is the pairing code and the sessions of the paired browsers of the home (OVERSIRE-1193). The roster of
// the group holds the browsers. WebSessions holds what the roster must not: the hash of each token and its access.
// It is the Browsers of the Server.
type WebSessions struct {
	path   string
	roster WebRoster
	srv    WebListener // holds the sockets of the browsers
	stream *Stream     // nil: the daemon has no page stream
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	list    []webToken
	code    string
	expires time.Time
	wrong   int
}

// NewWebSessions reads the sessions of the file path. A file that cannot be read gives no session.
func NewWebSessions(path string, roster WebRoster, srv WebListener, stream *Stream, log *slog.Logger, now func() time.Time) *WebSessions {
	s := &WebSessions{path: path, roster: roster, srv: srv, stream: stream, log: log, now: now}
	var f webFile
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &f) == nil {
		s.list = f.Sessions
	}
	return s
}

// home tells if this machine is the home. Sessions work only there.
func (s *WebSessions) home() bool {
	_, home := s.roster.Info()
	return home != "" && home == s.roster.Self().Machine
}

// GroupChanged closes the sockets of each browser when this machine is not the home. The store calls it while
// it holds its lock, so the question to the store runs later.
func (s *WebSessions) GroupChanged() {
	go func() {
		if !s.home() {
			s.srv.DropBrowsers()
		}
	}()
}

// Verify gives the browser of a session token. It works only on the home, while the roster has the browser
// and the last use is less than idleLimit ago.
func (s *WebSessions) Verify(token string) (Caller, bool) {
	if !strings.HasPrefix(token, tokenPrefix) || !s.home() {
		return Caller{}, false
	}
	want := hash(token)
	s.mu.Lock()
	i := slices.IndexFunc(s.list, func(x webToken) bool { return subtle.ConstantTimeCompare([]byte(x.Hash), []byte(want)) == 1 })
	var found webToken
	if i >= 0 {
		found = s.list[i]
	}
	s.mu.Unlock()
	if i < 0 {
		return Caller{}, false
	}
	d, ok := s.roster.Device(found.Device)
	if !ok || d.Kind != fleet.DeviceWeb || s.idle(d) {
		return Caller{}, false
	}
	return Caller{DeviceID: d.DeviceID, Name: d.Name, Kind: string(d.Kind), Machine: d.Machine, Access: found.Access}, true
}

func (s *WebSessions) idle(d fleet.GroupDevice) bool {
	last := d.IssuedAt
	if d.LastSeen != nil && d.LastSeen.After(last) {
		last = *d.LastSeen
	}
	return s.now().Sub(last) >= idleLimit
}

// Code opens a new pairing code. It replaces the open one.
func (s *WebSessions) Code() (fleet.WebCode, error) {
	if !s.home() {
		return fleet.WebCode{}, errNotHome
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return fleet.WebCode{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.code, s.expires, s.wrong = fmt.Sprintf("%06d", n), s.now().Add(codeLife).UTC(), 0
	return fleet.WebCode{Code: s.code, ExpiresAt: s.expires}, nil
}

// take uses the open code. A right code works one time. maxWrong wrong codes end it.
func (s *WebSessions) take(code string) bool {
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
func (s *WebSessions) Pair(ctx context.Context, code string, a fleet.WebAccess, userAgent string) (string, fleet.WebDevice, error) {
	if a != fleet.WebAnswer && a != fleet.WebFull {
		return "", fleet.WebDevice{}, errAccess
	}
	if !s.home() {
		return "", fleet.WebDevice{}, errNotHome
	}
	if !s.take(code) {
		return "", fleet.WebDevice{}, errBadCode
	}
	token := newToken(tokenPrefix)
	name := deviceName(userAgent)
	who := event.Actor{Type: event.ActorHuman, Via: "web@" + name}
	d, err := s.roster.AddBrowser(ctx, name, a, who)
	if err != nil {
		return "", fleet.WebDevice{}, err
	}
	s.mu.Lock()
	err = s.saveLocked(append(s.list, webToken{Device: d.DeviceID, Hash: hash(token), Access: a}))
	s.mu.Unlock()
	if err != nil {
		return "", fleet.WebDevice{}, errors.Join(err, s.roster.LeaveDevice(ctx, d.DeviceID, who))
	}
	return token, fleet.WebDevice{DeviceID: d.DeviceID, Name: d.Name, Access: a, PairedAt: d.IssuedAt, Active: true}, nil
}

// saveLocked writes list without the sessions of removed browsers, then keeps it.
func (s *WebSessions) saveLocked(list []webToken) error {
	list = slices.DeleteFunc(slices.Clone(list), func(x webToken) bool {
		_, ok := s.roster.Device(x.Device)
		return !ok
	})
	if err := config.WriteJSON(s.path, webFile{list}); err != nil {
		return err
	}
	s.list = list
	return nil
}

// SetAccess changes the access of a browser and closes its sockets.
func (s *WebSessions) SetAccess(ctx context.Context, id string, a fleet.WebAccess, who event.Actor) error {
	if a != fleet.WebAnswer && a != fleet.WebFull {
		return errAccess
	}
	if !s.home() {
		return errNotHome
	}
	d, ok := s.roster.Device(id)
	if !ok || d.Kind != fleet.DeviceWeb {
		return errNotFound
	}
	s.mu.Lock()
	i := slices.IndexFunc(s.list, func(x webToken) bool { return x.Device == id })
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
func (s *WebSessions) Devices() []fleet.WebDevice {
	g, _ := s.roster.Snapshot()
	home := s.home()
	s.mu.Lock()
	access := map[string]fleet.WebAccess{}
	for _, x := range s.list {
		access[x.Device] = x.Access
	}
	s.mu.Unlock()
	out := []fleet.WebDevice{}
	for _, d := range g.Devices {
		if d.Kind != fleet.DeviceWeb {
			continue
		}
		a, here := access[d.DeviceID]
		out = append(out, fleet.WebDevice{DeviceID: d.DeviceID, Name: d.Name, Access: a, PairedAt: d.IssuedAt, LastSeen: d.LastSeen,
			Active: home && here && !s.idle(d)})
	}
	slices.SortFunc(out, func(a, b fleet.WebDevice) int {
		return cmp.Or(b.PairedAt.Compare(a.PairedAt), cmp.Compare(a.DeviceID, b.DeviceID))
	})
	return out
}

// newToken gives prefix and 32 random bytes.
func newToken(prefix string) string {
	raw := make([]byte, 32)
	rand.Read(raw) // crypto/rand.Read never fails
	return prefix + base64.RawURLEncoding.EncodeToString(raw)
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
