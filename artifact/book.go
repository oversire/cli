package artifact

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/wire"
)

// Record is one artifact of the book: the versions, the target, the copies, the links on the
// ticket and the stable link token. LinkToken is not in the contract.
type Record struct {
	Key       string                       `json:"key"`
	Name      string                       `json:"name"`
	Kind      string                       `json:"kind"`
	Tier      string                       `json:"tier"`
	Uses      []string                     `json:"uses,omitempty"`
	Versions  []wire.ArtifactVersion       `json:"versions"`
	Target    string                       `json:"target"`
	Copies    map[string]wire.ArtifactCopy `json:"copies"`
	Offer     *ClaudeOffer                 `json:"offer,omitempty"`
	Trebi     *TrebiCopy                   `json:"trebi,omitempty"`
	Tracker   map[string]string            `json:"tracker"`
	Comments  int                          `json:"comments"`
	UpdatedAt time.Time                    `json:"updatedAt"`
	LinkToken string                       `json:"linkToken"`
}

// TrebiCopy is the artifact of the Trebi workspace that the publishes of a record update: its id
// and its last version, so a later put starts from that version.
type TrebiCopy struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// ClaudeOffer is the publish that a Claude target waits for: the account, the files that the
// agent publishes with the claude-artifacts MCP, and the claude.ai page to update. Static is
// true when the files are a portable build of a Tier B bundle. The copy is waiting until link.
type ClaudeOffer struct {
	Account     string              `json:"account"`
	Slug        string              `json:"slug,omitempty"`
	BaseVersion string              `json:"baseVersion,omitempty"`
	Files       []wire.ArtifactFile `json:"files,omitempty"`
	Static      bool                `json:"static,omitempty"`
}

// Book is the records of the artifacts of a daemon, in one JSON file.
type Book struct {
	mu      sync.Mutex
	path    string
	records map[string]Record
}

// OpenBook reads the book at path. A missing file is an empty book.
func OpenBook(path string) (*Book, error) {
	b := &Book{path: path, records: map[string]Record{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &b.records); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return b, nil
}

// Get gives the record of key and name.
func (b *Book) Get(key, name string) (Record, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.records[ID(key, name)]
	return r, ok
}

// Put keeps a record and writes the book through a temp file and a rename.
func (b *Book) Put(r Record) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.records == nil {
		b.records = map[string]Record{}
	}
	b.records[ID(r.Key, r.Name)] = r
	raw, err := json.MarshalIndent(b.records, "", "  ")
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
	Key     string
	Project string
	State   wire.ArtifactCopyState
}

// List gives the records that pass the filter, in the order of the key and the name.
func (b *Book) List(f Filter) []Record {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Record
	for _, r := range b.records {
		if f.Key != "" && r.Key != f.Key {
			continue
		}
		if f.Project != "" && ProjectOf(r.Key) != f.Project {
			continue
		}
		if f.State != "" && r.Copies[r.Target].State != f.State {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].Name < out[j].Name
	})
	return out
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

// ID is the id of an artifact in the store: the key in lower case, a dot, the name.
func ID(key, name string) string {
	return strings.ToLower(key) + "." + name
}

// ProjectOf gives the project of a ticket key: the part before the first dash.
func ProjectOf(key string) string {
	p, _, _ := strings.Cut(key, "-")
	return p
}

var nameChars = "abcdefghijklmnopqrstuvwxyz0123456789-"

// NormalName gives the name of an artifact: the --name, else the base of dir, in lower case;
// each character that is not a lower-case letter, a digit or a hyphen becomes a hyphen.
func NormalName(raw, dir string) (string, error) {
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
		return "", fmt.Errorf("The artifact name %q is not valid: use 1 to 64 lower-case letters, digits or hyphens.", raw)
	}
	return name, nil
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
