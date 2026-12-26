package artifact

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/session"
)

// errOldBook says that the records file is still the v1 book of the old daemon. NewService
// migrates it before it opens the book.
var errOldBook = errors.New("the artifact book is still in the v1 format")

// Record is one artifact of the book: the versions, the target, the copies, the ticket links,
// the systems that its draft holds, the stable link token, the link to one agent session and
// the closed links before it. LinkToken is not in the contract. Design is true for a canvas
// with boards of Claude Design; Source is the claude.ai link of a canvas that a pull imported
// (OVERSIRE-1011). A record of an old book has no link.
type Record struct {
	ID           string                       `json:"id"`
	Name         string                       `json:"name"`
	Title        string                       `json:"title,omitempty"`
	Tickets      []string                     `json:"tickets,omitempty"`
	Project      string                       `json:"project,omitempty"`
	Legacy       string                       `json:"legacy,omitempty"`
	Kind         string                       `json:"kind"`
	Tier         string                       `json:"tier"`
	Uses         []string                     `json:"uses,omitempty"`
	Capabilities []string                     `json:"capabilities,omitempty"`
	Design       bool                         `json:"design,omitempty"`
	Source       string                       `json:"source,omitempty"`
	Versions     []ArtifactVersion            `json:"versions"`
	Target       string                       `json:"target"`
	Copies       map[string]ArtifactCopy      `json:"copies"`
	Offer        *ClaudeOffer                 `json:"offer,omitempty"`
	Tracker      map[string]map[string]string `json:"tracker"`
	Systems      []string                     `json:"systems,omitempty"`
	Starter      string                       `json:"starter,omitempty"`
	Comments     int                          `json:"comments"`
	UpdatedAt    time.Time                    `json:"updatedAt"`
	LinkToken    string                       `json:"linkToken"`
	Session      *SessionLink                 `json:"session,omitempty"`
	Links        []SessionLink                `json:"links,omitempty"`
}

// SessionLink is one link of an artifact to an agent session, as the book keeps it. Session is
// the id in the session book: "" when the book did not know the session at the link. Title and
// Folder are kept, so a broken link still has a name. Cause is how the link came.
type SessionLink struct {
	Session        string     `json:"session"`
	HarnessSession string     `json:"harnessSession,omitempty"`
	Harness        string     `json:"harness,omitempty"`
	Runtime        string     `json:"runtime,omitempty"`
	Title          string     `json:"title,omitempty"`
	Folder         string     `json:"folder,omitempty"`
	Version        int        `json:"version"`
	At             time.Time  `json:"at"`
	By             string     `json:"by,omitempty"`
	Cause          string     `json:"cause,omitempty"`
	Until          *time.Time `json:"until,omitempty"`
}

// maxLinks is the number of closed links that the book keeps.
const maxLinks = 20

// setSession sets the link of the record to v, or clears it when v is nil. It closes the entry
// of the old link and keeps the last maxLinks closed links, the oldest first. It gives the old
// link, or nil when the record had none.
func (rec *Record) setSession(v *ArtifactSession, by, cause string, now time.Time) *SessionLink {
	old := rec.Session
	if old != nil {
		until := now
		rec.Links = append(rec.Links, *old)
		rec.Links[len(rec.Links)-1].Until = &until
		if len(rec.Links) > maxLinks {
			rec.Links = rec.Links[len(rec.Links)-maxLinks:]
		}
	}
	rec.Session = nil
	if v != nil {
		rec.Session = &SessionLink{Session: v.ID, HarnessSession: v.HarnessSession, Harness: v.Harness, Runtime: v.Runtime,
			Title: v.Title, Folder: v.Folder, Version: rec.LatestVersion(), At: now, By: by, Cause: cause}
	}
	return old
}

// names tells if the link is the link to s: the same harness session id, else the same book id.
func (l *SessionLink) names(s session.DaemonSession) bool {
	if l.HarnessSession != "" && s.HarnessSession != "" {
		return l.HarnessSession == s.HarnessSession
	}
	return l.Session == s.ID
}

// ClaudeOffer is the publish that a Claude target waits for: the account, the files that the
// agent publishes with the claude-artifacts MCP, and the claude.ai page to update. Static is
// true when the files are a portable build of a Tier B bundle. The copy is waiting until link.
type ClaudeOffer struct {
	Account     string         `json:"account"`
	Slug        string         `json:"slug,omitempty"`
	BaseVersion string         `json:"baseVersion,omitempty"`
	Files       []ArtifactFile `json:"files,omitempty"`
	Static      bool           `json:"static,omitempty"`
}

// bookFile is the JSON shape of the records file: v2 has the version and the records by id.
type bookFile struct {
	V       int               `json:"v"`
	Records map[string]Record `json:"records"`
}

// Book is the records of the artifacts of a daemon, in one JSON file.
type Book struct {
	mu      sync.Mutex
	path    string
	records map[string]Record
}

// OpenBook reads the book at path. A missing file is an empty book. A v1 file (a bare map)
// gives errOldBook: the caller migrates it first.
func OpenBook(path string) (*Book, error) {
	b := &Book{path: path, records: map[string]Record{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	var file bookFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if file.V == 0 {
		// A bare map is the v1 book. The migration reads it and writes the v2 file.
		return nil, errOldBook
	}
	b.records = file.Records
	if b.records == nil {
		b.records = map[string]Record{}
	}
	return b, nil
}

// Get gives the record of an id.
func (b *Book) Get(id string) (Record, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.records[id]
	return r, ok
}

// ByName gives the record that has the name. Names are unique on a daemon.
func (b *Book) ByName(name string) (Record, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.records {
		if r.Name == name {
			return r, true
		}
	}
	return Record{}, false
}

// Resolve gives the record of a reference: an id, else a name.
func (b *Book) Resolve(ref string) (Record, bool) {
	if r, ok := b.Get(ref); ok {
		return r, true
	}
	return b.ByName(ref)
}

// Put keeps a record and writes the book through a temp file and a rename.
func (b *Book) Put(r Record) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.records == nil {
		b.records = map[string]Record{}
	}
	b.records[r.ID] = r
	return b.save()
}

// Save writes the records that the caller changed, through a temp file and a rename.
func (b *Book) Save() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.save()
}

// IDs gives the set of the ids of the book, for NewID.
func (b *Book) IDs() map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]bool, len(b.records))
	for id := range b.records {
		out[id] = true
	}
	return out
}

func (b *Book) save() error {
	raw, err := json.MarshalIndent(bookFile{V: 2, Records: b.records}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(b.path), ".records-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, b.path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// Filter selects the rows of List.
type Filter struct {
	Ticket  string
	Project string
	State   ArtifactCopyState
	Kind    string
	Limit   int
}

// List gives the records that pass the filter, newest first (UpdatedAt, then ID). A Ticket
// filter matches any ticket of the record. A Project filter matches the project of the record
// or the project of any ticket. A Kind filter matches the kind of the record. Limit 0 takes all.
func (b *Book) List(f Filter) []Record {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Record
	for _, r := range b.records {
		if f.Ticket != "" && !hasTicket(r, f.Ticket) {
			continue
		}
		if f.Project != "" && !inProject(r, f.Project) {
			continue
		}
		if f.State != "" && r.Copies[r.Target].State != f.State {
			continue
		}
		if f.Kind != "" && r.Kind != f.Kind {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out
}

func hasTicket(r Record, key string) bool {
	for _, t := range r.Tickets {
		if t == key {
			return true
		}
	}
	return false
}

func inProject(r Record, project string) bool {
	if r.Project == project {
		return true
	}
	for _, t := range r.Tickets {
		if ProjectOf(t) == project {
			return true
		}
	}
	return false
}

// ByToken gives the record of a stable link token.
func (b *Book) ByToken(token string) (Record, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.records {
		if r.LinkToken != "" && r.LinkToken == token {
			return r, true
		}
	}
	return Record{}, false
}

// LegacyID is the id of the old rule: the key in lower case, a dot, the name. The migration
// is its only caller.
func LegacyID(key, name string) string {
	return strings.ToLower(key) + "." + name
}

// ProjectOf gives the project of a ticket key: the part before the first dash.
func ProjectOf(key string) string {
	p, _, _ := strings.Cut(key, "-")
	return p
}

const nameChars = "abcdefghijklmnopqrstuvwxyz0123456789-"

// reserved tells if name is a fixed path part of the /v1/artifacts routes. A name lookup on
// {id} cannot reach such a name.
func reserved(name string) bool { return name == "pending" || name == "move" || name == "pull" }

// NormalName gives the name of an artifact: the --name, else the base of dir, in lower case;
// each character that is not a lower-case letter, a digit or a hyphen becomes a hyphen. The
// reserved names pending, move and pull are refused.
func NormalName(raw, dir string) (string, error) {
	name, err := normalName(raw, dir)
	if err != nil {
		return "", err
	}
	if reserved(name) {
		return "", fmt.Errorf("The artifact name %q is reserved.", name) //nolint:staticcheck // a person reads the text
	}
	return name, nil
}

// normalName is NormalName without the rule of the reserved names. Put uses it for a name
// that the caller did not give, and adds a number when the base of the folder is reserved.
func normalName(raw, dir string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		name = strings.ToLower(strings.TrimSpace(filepath.Base(dir)))
	}
	var b strings.Builder
	for _, c := range name {
		if strings.ContainsRune(nameChars, c) {
			b.WriteRune(c)
			continue
		}
		b.WriteByte('-')
	}
	name = strings.Trim(b.String(), "-")
	if name == "" || len(name) > 64 {
		return "", fmt.Errorf("The artifact name %q is not valid: use 1 to 64 lower-case letters, digits or hyphens.", raw) //nolint:staticcheck // a person reads the text
	}
	return name, nil
}

// Slug gives the slug of a text: lower case, each run of characters that are not a letter or a
// digit becomes one hyphen, the hyphens are trimmed, and 40 characters at most (at a hyphen
// when it can). Empty text gives "artifact".
func Slug(text string) string {
	text = strings.ToLower(text)
	var b strings.Builder
	dash := false
	for _, c := range text {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
			dash = false
			continue
		}
		if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "artifact"
	}
	if len(out) > 40 {
		out = out[:40]
		if i := strings.LastIndexByte(out, '-'); i > 0 {
			out = out[:i]
		}
		out = strings.Trim(out, "-")
	}
	return out
}

const idAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// errNoID says that NewID could not find a free suffix.
var errNoID = errors.New("no free artifact id")

// NewID gives a new artifact id: <slug>-<4 characters>, and tries again when the id is in
// used. It gives errNoID after 8 clashes. rnd is crypto/rand.Reader in the daemon and a fake
// source in tests.
func NewID(slug string, used map[string]bool, rnd io.Reader) (string, error) {
	if rnd == nil {
		rnd = rand.Reader
	}
	for range 8 {
		var raw [4]byte
		if _, err := io.ReadFull(rnd, raw[:]); err != nil {
			return "", err
		}
		suffix := make([]byte, 4)
		for i, c := range raw {
			suffix[i] = idAlphabet[int(c)%len(idAlphabet)]
		}
		id := slug + "-" + string(suffix)
		if !used[id] {
			return id, nil
		}
	}
	return "", errNoID
}

// NewToken gives a stable link token: 16 random bytes as 32 hex characters.
func NewToken() (string, error) {
	return randomHex(16)
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
