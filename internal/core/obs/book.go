package obs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	fileName = "daemon.jsonl"
	oldName  = "daemon.jsonl.1"
	maxFile  = 5 << 20
)

// One record of the log.
//
// Go-only: it holds no secret.
//
//contract:logs
type LogLine struct {
	At      time.Time         `json:"at" contract:"format=date-time"`
	Level   string            `json:"level" contract:"enum=debug|info|warn|error type=string"` // debug, info, warn or error
	Message string            `json:"message"`
	Attrs   map[string]string `json:"attrs,omitempty"`
}

// The answer of GET /v1/logs. lines has the oldest first.
//
//contract:logs
type LogsPage struct {
	Lines []LogLine `json:"lines"`
	// The level that the daemon writes.
	Level string `json:"level" contract:"enum=debug|info|warn|error type=string"`
	// OVERSIRE_LOG_LEVEL is set, so it wins over the setting.
	Fixed bool `json:"fixed,omitempty"`
	// There are older lines.
	More bool `json:"more,omitempty"`
}

// The body of PUT /v1/logs/settings.
//
//contract:logs
type LogsSettings struct {
	Level string `json:"level" contract:"enum=debug|info type=string"` // debug or info
}

// One event or one log line of a trace.
//
//contract:logs
type TraceRow struct {
	At time.Time `json:"at" contract:"format=date-time"`
	// web is a report of a page of the browser.
	Signal string `json:"signal" contract:"enum=event|log|web type=string"` // event, log or web
	Source string `json:"source"`
	// A private event gives only its kind.
	Text string `json:"text"`
	Item string `json:"item,omitempty"`
	// The id of the event that started the work.
	Cause string `json:"cause,omitempty"`
}

// The answer of GET /v1/traces/{trace}. rows has the oldest first.
//
//contract:logs
type TracePage struct {
	// The newest trace that fits the characters, or empty when no trace fits.
	Trace string     `json:"trace"` // the newest trace that fits, or "" when no trace fits
	Rows  []TraceRow `json:"rows"`
	// The other traces that fit the characters.
	Others []string `json:"others,omitempty"`
	// The trace has more rows.
	More bool `json:"more,omitempty"`
}

// Book is the slog handler of the daemon: each record goes to a writer and, redacted, to a file that the Logs page
// reads (OVERSIRE-1318).
type Book struct {
	files  *files
	level  *slog.LevelVar
	next   slog.Handler
	attrs  map[string]string // of WithAttrs
	prefix string            // of WithGroup
}

type files struct {
	mu   sync.Mutex
	dir  string // empty until Keep: a command writes no file
	file *os.File
	size int
}

// NewBook gives a book that writes text to w. It writes no file until Keep.
func NewBook(w io.Writer, level *slog.LevelVar) *Book {
	return &Book{files: &files{}, level: level, next: slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})}
}

// Keep writes each later record also to dir/daemon.jsonl. Only the daemon calls it.
func (b *Book) Keep(dir string) error {
	f := b.files
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f.dir = dir
	return f.open()
}

func (f *files) open() error {
	file, err := os.OpenFile(filepath.Join(f.dir, fileName), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := file.Stat()
	if err != nil {
		return errors.Join(err, file.Close())
	}
	f.file, f.size = file, int(st.Size())
	return nil
}

func (f *files) close() {
	if f.file != nil {
		_ = f.file.Close()
		f.file = nil
	}
}

// write keeps one line. A failure is silent: the log cannot log its own failure.
func (f *files) write(line LogLine) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.file == nil {
		return
	}
	raw, err := json.Marshal(line)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	if f.size+len(raw) > maxFile {
		f.close() // Windows renames no open file
		_ = os.Rename(filepath.Join(f.dir, fileName), filepath.Join(f.dir, oldName))
		if f.open() != nil {
			return
		}
	}
	n, _ := f.file.Write(raw)
	f.size += n
}

// Close closes the log file. Each later record goes only to the writer of NewBook.
func (b *Book) Close() {
	b.files.mu.Lock()
	defer b.files.mu.Unlock()
	b.files.close()
}

// SetLevel sets the lowest level that the daemon writes.
func (b *Book) SetLevel(l slog.Level) { b.level.Set(l) }

// Level gives the lowest level that the daemon writes.
func (b *Book) Level() slog.Level { return b.level.Level() }

func (b *Book) Enabled(ctx context.Context, l slog.Level) bool { return b.next.Enabled(ctx, l) }

func (b *Book) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, redact(r.Message), r.PC)
	attrs := maps.Clone(b.attrs)
	if attrs == nil {
		attrs = map[string]string{}
	}
	r.Attrs(func(a slog.Attr) bool {
		a = clean(a)
		out.AddAttrs(a)
		flatten(attrs, b.prefix, a)
		return true
	})
	if t := Trace(ctx); t != "" && attrs[b.prefix+"trace"] == "" {
		out.AddAttrs(slog.String("trace", t))
		attrs[b.prefix+"trace"] = t
	}
	b.files.write(LogLine{At: r.Time.UTC(), Level: strings.ToLower(r.Level.String()), Message: out.Message, Attrs: attrs})
	return b.next.Handle(ctx, out)
}

func (b *Book) WithAttrs(as []slog.Attr) slog.Handler {
	c := *b
	c.attrs = maps.Clone(b.attrs)
	if c.attrs == nil {
		c.attrs = map[string]string{}
	}
	cleaned := make([]slog.Attr, len(as))
	for i, a := range as {
		cleaned[i] = clean(a)
		flatten(c.attrs, b.prefix, cleaned[i])
	}
	c.next = b.next.WithAttrs(cleaned)
	return &c
}

func (b *Book) WithGroup(name string) slog.Handler {
	if name == "" {
		return b
	}
	c := *b
	c.next, c.prefix = b.next.WithGroup(name), b.prefix+name+"."
	return &c
}

// clean gives an attribute with no secret.
func clean(a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	switch {
	case a.Value.Kind() == slog.KindGroup:
		group := slices.Clone(a.Value.Group())
		for i := range group {
			group[i] = clean(group[i])
		}
		a.Value = slog.GroupValue(group...)
	case secretName.MatchString(a.Key):
		a.Value = slog.StringValue(mask)
	case a.Value.Kind() == slog.KindString:
		a.Value = slog.StringValue(redact(a.Value.String()))
	case a.Value.Kind() == slog.KindAny:
		v := a.Value.Any()
		if raw, ok := v.([]byte); ok {
			v = string(raw)
		}
		a.Value = slog.StringValue(redact(fmt.Sprintf("%+v", v)))
	}
	return a
}

func flatten(into map[string]string, prefix string, a slog.Attr) {
	if a.Value.Kind() == slog.KindGroup {
		if a.Key != "" {
			prefix += a.Key + "."
		}
		for _, g := range a.Value.Group() {
			flatten(into, prefix, g)
		}
		return
	}
	if a.Key != "" {
		into[prefix+a.Key] = a.Value.String()
	}
}

// Filter picks lines of the log. The zero value of a field picks all.
type Filter struct {
	Level  slog.Level // the lowest level
	Query  string     // a part of the message or of an attribute, in any case
	Source string     // the attribute source
	Trace  string     // the start of the attribute trace
	Before time.Time  // only older lines
	Limit  int        // the newest lines
}

// matches tells if the filter picks the line. Limit plays no part.
func (f Filter) matches(l LogLine) bool {
	var level slog.Level
	if level.UnmarshalText([]byte(l.Level)) != nil || level < f.Level || !f.Before.IsZero() && !l.At.Before(f.Before) {
		return false
	}
	if f.Source != "" && l.Attrs["source"] != f.Source || !strings.HasPrefix(l.Attrs["trace"], f.Trace) {
		return false
	}
	query := strings.ToLower(f.Query)
	has := func(text string) bool { return strings.Contains(strings.ToLower(text), query) }
	if query == "" || has(l.Message) {
		return true
	}
	for k, v := range l.Attrs {
		if has(k + "=" + v) {
			return true
		}
	}
	return false
}

// Read gives the lines that match, oldest first. more tells that older lines match too.
func (b *Book) Read(f Filter) (lines []LogLine, more bool, err error) {
	b.files.mu.Lock()
	dir := b.files.dir
	b.files.mu.Unlock()
	lines = []LogLine{}
	if dir == "" {
		return lines, false, nil
	}
	for _, name := range []string{oldName, fileName} {
		file, err := os.Open(filepath.Join(dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		s := bufio.NewScanner(file)
		s.Buffer(nil, maxFile)
		for s.Scan() {
			var l LogLine
			if json.Unmarshal(s.Bytes(), &l) == nil && f.matches(l) {
				lines = append(lines, l)
			}
		}
		if err := errors.Join(s.Err(), file.Close()); err != nil {
			return nil, false, err
		}
	}
	if f.Limit > 0 && len(lines) > f.Limit {
		return lines[len(lines)-f.Limit:], true, nil
	}
	return lines, false, nil
}

// Clear deletes the lines of the files.
func (b *Book) Clear() error {
	f := b.files
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dir == "" {
		return nil
	}
	f.close()
	for _, name := range []string{oldName, fileName} {
		if err := os.Remove(filepath.Join(f.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.Join(err, f.open())
		}
	}
	return f.open()
}
