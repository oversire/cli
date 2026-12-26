// Package settings holds the shared settings of the home daemon (OVERSIRE-1253). The keys and the bytes of a section
// are those of HomeSettings in the app, so the app and the daemon give one hash for one value.
package settings

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
)

type Section string

const (
	Repos    Section = "repos"
	CI       Section = "ci"
	Projects Section = "projects"
	Linking  Section = "linking"
	Agents   Section = "agents"
	AIJobs   Section = "aiJobs"
	Sessions Section = "sessions"
	Engine   Section = "engine"
	Snap     Section = "snap"
	Notices  Section = "notices"
	Backup   Section = "backup" // only a person changes it
)

// Sections gives each section, in the order of the doc.
func Sections() []Section {
	return []Section{Repos, CI, Projects, Linking, Agents, AIJobs, Sessions, Engine, Snap, Notices, Backup}
}

// Title is the name of the section in the texts.
func (s Section) Title() string {
	return map[Section]string{Repos: "Repos", CI: "CI", Projects: "Projects", Linking: "Linking",
		Agents: "Agents", AIJobs: "AI jobs", Sessions: "Sessions", Engine: "AI engine", Snap: "Snap basket",
		Notices: "Notification", Backup: "Backup"}[s]
}

// ofDaemon tells that only the daemon has the section: it is not in the settings doc of the app.
func (s Section) ofDaemon() bool { return s == Engine || s == Snap || s == Notices || s == Backup }

// flat tells that the doc holds the keys of the section at its top level.
func (s Section) flat() bool { return s == Repos || s == CI || s == Sessions }

// defaultsJSON holds the value of each section of an app with no settings.
//
//go:embed defaults.json
var defaultsJSON []byte

var (
	ErrConflict = errors.New("the settings changed")
	ErrInvalid  = errors.New("the value is not valid")
	errRunbook  = app.Refuse(app.Invalid, "An agent cannot delete a runbook. Ask the user to run oversire runbook rm.")
	errBackup   = app.Refuse(app.Invalid, "An agent cannot change the backup settings. Ask the user to run oversire backup folder.")
)

// AccountSummary is one service of the home in the settings doc, with no secret.
type AccountSummary struct {
	Kind        string   `json:"kind"`
	Provider    string   `json:"provider"`
	DisplayName string   `json:"displayName"`
	Detail      string   `json:"detail"`
	Status      string   `json:"status"`
	Features    []string `json:"features"`
}

// Rows writes the event rows.
type Rows interface {
	Add(ctx context.Context, d event.Draft)
}

// Peers is one HTTP call to a different daemon. An answer that is not 2xx gives *app.RemoteError. No answer gives an
// error that is app.ErrDown.
type Peers interface {
	Do(ctx context.Context, method, url, token string, in, out any) error
}

type Options struct {
	Path    string
	Machine string
	Rows    Rows
	Peers   Peers
	Log     *slog.Logger
}

type address struct {
	Format  string `json:"format"`
	BaseURL string `json:"baseURL"`
}

type entry struct {
	Value json.RawMessage `json:"value"`
	// From is the hash of the last value that an app sent.
	From string `json:"from,omitempty"`
	// Address is the engine address that a person set.
	Address *address `json:"address,omitempty"`
}

type file struct {
	V        int               `json:"v"`
	Sections map[Section]entry `json:"sections"`
}

type Book struct {
	o     Options
	bad   error
	mu    sync.Mutex
	file  file
	now   map[Section][]byte // the JSON that Now decodes; nil after a change of file
	watch []func([]Section)
}

// Open reads the file. With an error the book is still usable for reads: it keeps the file and refuses each change.
func Open(o Options) (*Book, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	b := &Book{o: o, file: file{V: 1, Sections: map[Section]entry{}}}
	raw, err := os.ReadFile(o.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return b, nil
	case err == nil:
		var f file
		if err = json.Unmarshal(raw, &f); err == nil && f.V != 1 {
			err = fmt.Errorf("version %d is not known", f.V)
		}
		if err == nil && f.Sections != nil {
			b.file = f
		}
	}
	if err != nil {
		b.bad = fmt.Errorf("The settings file %s is not valid: %w", o.Path, err) //nolint:staticcheck // a person reads the text
		return b, b.bad
	}
	return b, nil
}

// Machine gives the machine of the book.
func (b *Book) Machine() string { return b.o.Machine }

// Usable tells that the book has a good file with shared settings. The sections of the daemon alone do not count.
func (b *Book) Usable() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bad == nil && b.shared()
}

// Unset tells that there are no shared settings yet, and no bad file.
func (b *Book) Unset() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bad == nil && !b.shared()
}

// shared tells if the book has a section that the machines share. The caller holds mu.
func (b *Book) shared() bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(b.file.Sections)), func(s Section) bool { return !s.ofDaemon() })
}

// Watch adds a function that runs after a change of values is in the file.
func (b *Book) Watch(fn func([]Section)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.watch = append(b.watch, fn)
}

// Shown is one section as settings.show gives it.
type Shown struct {
	Value map[string]any `json:"value"`
	Hash  string         `json:"hash"`
}

// Show gives the value and the hash of each named section. A bad file gives its error.
func (b *Book) Show(names []Section) (map[Section]Shown, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bad != nil {
		return nil, b.bad
	}
	out := map[Section]Shown{}
	for _, s := range names {
		v := b.value(s)
		out[s] = Shown{v, hash(v)}
	}
	return out, nil
}

// Now gives the typed settings. Each caller gets its own copy.
func (b *Book) Now() Settings {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.now == nil {
		b.now = map[Section][]byte{}
		for _, name := range Sections() {
			b.now[name] = canon(b.value(name))
		}
	}
	var s Settings
	for name, raw := range b.now {
		_ = json.Unmarshal(raw, s.field(name)) // a value in the file passed this decode before
	}
	return s
}

func (s *Settings) field(name Section) any {
	switch name {
	case Repos:
		return &s.Repos
	case CI:
		return &s.CI
	case Projects:
		return &s.Projects
	case Linking:
		return &s.Linking
	case Agents:
		return &s.Agents
	case AIJobs:
		return &s.AIJobs
	case Sessions:
		return &s.Sessions
	case Snap:
		return &s.Snap
	case Notices:
		return &s.Notices
	case Backup:
		return &s.Backup
	}
	return &s.Engine
}

// value gives the keys of a section: the defaults below the keys of the file.
func (b *Book) value(s Section) map[string]any {
	var stored map[string]any
	if e, ok := b.file.Sections[s]; ok {
		stored, _ = DecodeObject(e.Value)
	}
	return withDefaults(s, stored)
}

// withDefaults gives the keys of v over the defaults of the section. It drops a key with no value, as the app does.
func withDefaults(s Section, v map[string]any) map[string]any {
	out := defaultOf(s)
	maps.Copy(out, v)
	maps.DeleteFunc(out, func(_ string, e any) bool { return e == nil })
	return out
}

func defaultOf(s Section) map[string]any {
	all, _ := DecodeObject(defaultsJSON)
	v, _ := all[string(s)].(map[string]any)
	return v
}

// DecodeObject reads a JSON object and keeps its numbers as they are.
func DecodeObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if v == nil {
		return nil, ErrInvalid
	}
	return v, nil
}

// canon gives the bytes of the app for a value: sorted keys and escaped slashes.
func canon(v any) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // a decoded JSON value and the types of this package always encode
	// The two places where the JSON of Go differs from the JSON of the app.
	swift := strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029", `/`, `\/`)
	return []byte(swift.Replace(strings.TrimSuffix(out.String(), "\n")))
}

func hash(v any) string {
	sum := sha256.Sum256(canon(v))
	return hex.EncodeToString(sum[:])
}

// valid tells if a section value can be in the file: the typed view decodes, and each key has the type of its default.
// The app cannot decode the doc when a type differs.
func valid(s Section, v map[string]any) bool {
	var t Settings
	if json.Unmarshal(canon(v), t.field(s)) != nil || s == Backup && t.Backup.Folder != "" && !filepath.IsAbs(t.Backup.Folder) {
		return false
	}
	return sameTypes(defaultOf(s), v)
}

func sameTypes(def, v any) bool {
	d, ok := def.(map[string]any)
	if !ok {
		return def == nil || v == nil || reflect.TypeOf(def) == reflect.TypeOf(v)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for k, e := range m {
		if !sameTypes(d[k], e) {
			return false
		}
	}
	return true
}

// changedKeys gives the keys with another value, sorted.
func changedKeys(a, b map[string]any) []string {
	all := maps.Clone(a)
	maps.Copy(all, b)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(all)) {
		if !bytes.Equal(canon(a[k]), canon(b[k])) {
			out = append(out, k)
		}
	}
	return out
}

// Patch replaces the value of a section, when baseHash is the hash of the value now. A key that the value does not
// have gets its default.
func (b *Book) Patch(ctx context.Context, who event.Actor, s Section, value json.RawMessage, baseHash string) ([]string, error) {
	return b.change(ctx, who, s, func(old map[string]any) (map[string]any, string, error) {
		if baseHash == "" || baseHash != hash(old) {
			return nil, "", ErrConflict
		}
		given, err := DecodeObject(value)
		if err != nil {
			return nil, "", ErrInvalid
		}
		next := withDefaults(s, given)
		if err := keepRunbooks(who, s, old, next); err != nil {
			return nil, "", err
		}
		// An app that sends this value again in its settings doc changes nothing.
		from := ""
		if who.Type == event.ActorHuman && strings.HasPrefix(who.Via, "app") {
			from = hash(next)
		}
		return next, from, nil
	})
}

// Edit reads, changes and writes a section under one lock.
func (b *Book) Edit(ctx context.Context, who event.Actor, s Section, change func(map[string]any) error) ([]string, error) {
	return b.change(ctx, who, s, func(old map[string]any) (map[string]any, string, error) {
		next, _ := DecodeObject(canon(old))
		return next, "", change(next)
	})
}

// Set sets the values of one section by their paths, for example ci.approve. An agent removes no runbook with it.
func (b *Book) Set(ctx context.Context, who event.Actor, s Section, values map[string]any) ([]string, error) {
	return b.Edit(ctx, who, s, func(v map[string]any) error {
		old, _ := DecodeObject(canon(v))
		// A parent comes before its keys.
		for _, path := range slices.Sorted(maps.Keys(values)) {
			if !setPath(s, v, path, values[path]) {
				return app.Refuse(app.Invalid, "%s has no setting %s.", s.Title(), path)
			}
		}
		return keepRunbooks(who, s, old, v)
	})
}

// keepRunbooks refuses a settings command of an agent that removes a runbook. An agent adds and changes runbooks.
// Only a person removes one: an open run or the queue can use it (OVERSIRE-1277).
func keepRunbooks(who event.Actor, s Section, old, next map[string]any) error {
	if s != Projects || who.Type != event.ActorAgent {
		return nil
	}
	ids := func(projects map[string]any) []any {
		runtime, _ := projects["runtime"].(map[string]any)
		list, _ := runtime["runbooks"].([]any)
		var out []any
		for _, r := range list {
			m, _ := r.(map[string]any)
			out = append(out, m["id"])
		}
		return out
	}
	have := ids(next)
	if slices.ContainsFunc(ids(old), func(id any) bool { return !slices.Contains(have, id) }) {
		return errRunbook
	}
	return nil
}

// setPath sets one key of a section by its dot path. A null removes the key. It gives false for a path that the
// section and its typed view do not have. A map with free keys takes a new last word.
func setPath(s Section, v map[string]any, path string, value any) bool {
	var t Settings
	typ := reflect.TypeOf(t.field(s)).Elem()
	var def any = defaultOf(s)
	words := strings.Split(path, ".")
	for i, word := range words {
		defs, _ := def.(map[string]any)
		next, known := fieldType(typ, word)
		_, present := v[word]
		if i == len(words)-1 {
			if value == nil {
				delete(v, word)
			} else {
				v[word] = value
			}
			return present || known || defs != nil && len(defs) == 0 // an empty default map has free keys
		}
		child, ok := v[word].(map[string]any)
		if !ok {
			// A struct key with no value yet. A missing key of a free map is unknown.
			if present || !known || typ.Kind() == reflect.Map {
				return false
			}
			child = map[string]any{}
			v[word] = child
		}
		v, typ, def = child, next, defs[word]
	}
	return false
}

// fieldType gives the type below one key of a typed view. known is false when the type does not name the key.
func fieldType(t reflect.Type, key string) (next reflect.Type, known bool) {
	switch {
	case t == nil:
	case t.Kind() == reflect.Map:
		return t.Elem(), true
	case t.Kind() == reflect.Struct:
		for f := range t.Fields() {
			if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == key {
				return f.Type, true
			}
		}
	}
	return nil, false
}

const (
	oldFiles = "Its files: oversire vendor run --project {project} -- wi attachment download {item} --dir .oversire/{key}"
	newFiles = "Its files: oversire item attachment ls {key} lists them. " +
		"oversire item attachment get {key} ID --out .oversire/{key}/NAME saves one."
)

// RenewPrompts gives a stored prompt that is equal to its old default the new default. It keeps a text of the user.
func (b *Book) RenewPrompts(ctx context.Context, who event.Actor) error {
	if b.Unset() {
		return nil
	}
	defaults, _ := defaultOf(Projects)["runtime"].(map[string]any)
	// The lines of the default prompts from before `oversire item attachment`, each with its new line.
	oldLines := map[string][2]string{
		"refinePrompt":        {oldFiles, newFiles},
		"sessionIntakePrompt": {oldFiles, newFiles},
		"snapPrompt": {"Download them: oversire vendor run --project {project} -- wi attachment download {item} --dir {dir}",
			"Download them: oversire item attachment ls {key}, then for each file oversire item attachment get {key} ID --out {dir}/NAME"},
	}
	_, err := b.Edit(ctx, who, Projects, func(v map[string]any) error {
		runtime, _ := v["runtime"].(map[string]any)
		for key, line := range oldLines {
			stored, _ := runtime[key].(string)
			if next, _ := defaults[key].(string); stored != "" && strings.Replace(stored, line[0], line[1], 1) == next {
				runtime[key] = next
			}
		}
		return nil
	})
	return err
}

// change writes the value that next gives, and the row and the watchers when a key changed.
func (b *Book) change(ctx context.Context, who event.Actor, s Section, next func(map[string]any) (map[string]any, string, error)) ([]string, error) {
	keys, watch, err := b.commit(who, s, next)
	if err != nil || len(keys) == 0 {
		return keys, err
	}
	b.row(ctx, who, s, keys)
	for _, fn := range watch {
		fn([]Section{s})
	}
	return keys, nil
}

func (b *Book) commit(who event.Actor, s Section, next func(map[string]any) (map[string]any, string, error)) ([]string, []func([]Section), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bad != nil {
		return nil, nil, b.bad
	}
	if s == Backup && who.Type == event.ActorAgent {
		return nil, nil, errBackup
	}
	old := b.value(s)
	v, from, err := next(old)
	if err != nil {
		return nil, nil, err
	}
	if !valid(s, v) {
		return nil, nil, ErrInvalid
	}
	maps.DeleteFunc(v, func(_ string, e any) bool { return e == nil })
	keys := changedKeys(old, v)
	e, stored := b.file.Sections[s]
	before := e
	if len(keys) > 0 || !stored {
		e.Value = canon(v)
	}
	if from != "" {
		e.From = from
	}
	if s == Engine && who.Type == event.ActorHuman {
		e.Address = personAddress(e.Address, old, v)
	}
	// Nothing to write: no new value, no new hash of an app and no new address.
	if len(keys) == 0 && e.From == before.From && e.Address == before.Address {
		return nil, nil, nil
	}
	if err := b.save(map[Section]entry{s: e}); err != nil {
		return nil, nil, err
	}
	return keys, slices.Clone(b.watch), nil
}

// personAddress gives the engine address after a change of a person. A change of the format alone does not take over
// an address that no person set.
func personAddress(have *address, old, next map[string]any) *address {
	text := func(v map[string]any, k string) string { s, _ := v[k].(string); return s }
	oldURL, url := text(old, "baseURL"), text(next, "baseURL")
	trusted := oldURL == "" || have != nil && have.BaseURL == oldURL
	if url != oldURL || trusted && text(next, "format") != text(old, "format") {
		return &address{Format: text(next, "format"), BaseURL: url}
	}
	return have
}

// save writes the file with the new entries. The book takes them only when the write is good.
func (b *Book) save(entries map[Section]entry) error {
	f := file{V: 1, Sections: maps.Clone(b.file.Sections)}
	maps.Copy(f.Sections, entries)
	if err := config.WriteJSON(b.o.Path, f); err != nil {
		return err
	}
	b.file, b.now = f, nil
	return nil
}

func (b *Book) row(ctx context.Context, who event.Actor, s Section, keys []string) {
	now := time.Now().UTC()
	payload, _ := json.Marshal(map[string]any{"section": s, "keys": keys, "from": who.Machine})
	b.o.Rows.Add(ctx, event.Draft{
		ID:        fmt.Sprintf("settings:%s:-:%s:%d", b.o.Machine, s, now.UnixNano()),
		At:        now,
		Kind:      KindSettingsChanged,
		ActorType: who.Type,
		Actor:     who.Name,
		Via:       who.Via,
		Summary:   s.Title() + " settings changed from " + who.Machine,
		Payload:   payload,
	})
}

// EngineAddress gives the format and the address of the AI service that a person set last.
func (b *Book) EngineAddress() (format, baseURL string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.file.Sections[Engine].Address
	if a == nil {
		return "", "", false
	}
	return a.Format, a.BaseURL, true
}

// Import takes each section of a settings doc of an app that the app changed since its last value here. It gives the
// sections with another value.
func (b *Book) Import(doc json.RawMessage) ([]Section, error) {
	in, err := DecodeObject(doc)
	if err != nil {
		return nil, fmt.Errorf("settings doc: %w", err)
	}
	changed, watch, err := b.take(in)
	if len(changed) > 0 {
		for _, fn := range watch {
			fn(changed)
		}
	}
	return changed, err
}

func (b *Book) take(in map[string]any) ([]Section, []func([]Section), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bad != nil {
		return nil, nil, b.bad
	}
	// The doc of a daemon has no hash for a section with no value.
	given, hashed := in["hashes"].(map[string]any)
	entries := map[Section]entry{}
	var changed []Section
	var errs []error
	for _, s := range Sections() {
		if s.ofDaemon() || hashed && given[string(s)] == nil {
			continue
		}
		v := docSection(in, s)
		if len(v) == 0 && s != Sessions {
			continue
		}
		v = withDefaults(s, v)
		e := b.file.Sections[s]
		h := hash(v)
		if e.From == h {
			continue
		}
		if !valid(s, v) {
			errs = append(errs, fmt.Errorf("settings doc: the value of %s is not valid", s))
			continue
		}
		if h != hash(b.value(s)) {
			changed = append(changed, s)
		}
		e.Value, e.From = canon(v), h
		entries[s] = e
	}
	if len(entries) > 0 {
		if err := b.save(entries); err != nil {
			return nil, nil, err
		}
	}
	return changed, slices.Clone(b.watch), errors.Join(errs...)
}

// docSection gives the value of a section in a settings doc of an app, or nil.
func docSection(doc map[string]any, s Section) map[string]any {
	if !s.flat() {
		v, _ := doc[string(s)].(map[string]any)
		return v
	}
	v := map[string]any{}
	for k := range defaultOf(s) {
		if e, ok := doc[k]; ok {
			v[k] = e
		}
	}
	// The doc of an app has no sessions key when the home runs the sessions.
	if e, ok := doc[string(Sessions)]; ok && s == Sessions {
		v[string(Sessions)] = e
	}
	return v
}

// Doc gives the body of the settings doc (HomeSettings v1). The sections of the daemon are not in it.
// A section with no value in the file has no hash: the app of the home then sends its own. A bad file gives no doc.
func (b *Book) Doc(accounts []AccountSummary) json.RawMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bad != nil {
		return nil
	}
	if accounts == nil {
		accounts = []AccountSummary{}
	}
	hashes := map[string]string{}
	doc := map[string]any{"v": 1, "accounts": accounts, "hashes": hashes}
	for _, s := range Sections() {
		if s.ofDaemon() {
			continue
		}
		v := b.value(s)
		if _, ok := b.file.Sections[s]; ok {
			hashes[string(s)] = hash(v)
		}
		if s.flat() {
			maps.Copy(doc, v)
		} else {
			doc[string(s)] = v
		}
	}
	// The app writes the keys of an account summary in sorted order too.
	plain, _ := DecodeObject(canon(doc))
	return canon(plain)
}

// Stored is the file as GET /v1/settings gives it: each entry with the hash of its value.
type Stored struct {
	Sections map[Section]storedSection `json:"sections"`
}

type storedSection struct {
	entry
	Hash string `json:"hash"`
}

// Stored gives the entries of the file. A bad file gives its error.
func (b *Book) Stored() (Stored, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bad != nil {
		return Stored{}, b.bad
	}
	out := Stored{Sections: map[Section]storedSection{}}
	for s, e := range b.file.Sections {
		out.Sections[s] = storedSection{entry: e, Hash: hash(b.value(s))}
	}
	return out, nil
}

// TakeHome copies the settings of the old home (group.HomeTaker). An old daemon has none.
func (b *Book) TakeHome(ctx context.Context, base, token string) (int, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var in Stored
	err := b.o.Peers.Do(ctx, "GET", base+"/v1/settings", token, nil, &in)
	remote, answered := errors.AsType[*app.RemoteError](err)
	switch {
	case errors.Is(err, app.ErrDown):
		return 0, true, nil
	case answered && remote.Code == 404:
		return 0, false, nil
	case answered:
		return 0, false, fmt.Errorf("settings: the old home answered %s", remote.Status)
	case err != nil:
		return 0, false, fmt.Errorf("settings: the answer of the old home: %w", err)
	}
	entries := map[Section]entry{}
	for s, e := range in.Sections {
		entries[s] = e.entry
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.bad != nil:
		return 0, false, b.bad
	case len(entries) == 0:
		return 0, false, nil
	}
	return len(entries), false, b.save(entries)
}
