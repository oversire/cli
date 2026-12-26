package verify

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oversire/cli/internal/checks"
)

// MaxLog is the default size of one log.
const MaxLog = 20 << 20

// Logs keeps the output of the runs, one file for each run (<data>/verify/logs).
type Logs struct {
	dir string
	max int64
}

// NewLogs makes the log store. A log stops at max bytes.
func NewLogs(dir string, max int64) *Logs { return &Logs{dir: dir, max: max} }

func (l *Logs) path(id string) string { return filepath.Join(l.dir, filepath.Base(id)+".log") }

// Create makes the log of a run. A write after the limit is dropped with no error, so the command goes on.
func (l *Logs) Create(id string) (io.WriteCloser, error) {
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(l.path(id), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	return &limited{f: f, left: l.max}, nil
}

type limited struct {
	mu   sync.Mutex
	f    *os.File
	left int64
	cut  bool
}

func (w *limited) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cut {
		return len(p), nil
	}
	if int64(len(p)) > w.left {
		_, _ = w.f.Write(p[:w.left])
		_, _ = w.f.WriteString("\n[OverSire stopped this log at the size limit.]\n")
		w.left, w.cut = 0, true
		return len(p), nil
	}
	w.left -= int64(len(p))
	return w.f.Write(p)
}

func (w *limited) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.f.Close()
}

// Read gives at most max bytes of the log from the byte offset after. Done is false: the caller knows the state of the run.
// The data ends at a whole character, so Next can be less than after+max.
func (l *Logs) Read(id string, after int64, max int) (checks.VerifyLog, error) {
	out := checks.VerifyLog{Run: id, Next: after}
	f, err := os.Open(l.path(id))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	defer f.Close()
	buf := make([]byte, max)
	n, err := f.ReadAt(buf, after)
	if err != nil && err != io.EOF {
		return out, err
	}
	buf = buf[:n]
	// Cut a partial character at the end. A read that reached the end of the file keeps it.
	for i := 1; i < utf8.UTFMax && i <= len(buf); i++ {
		if utf8.RuneStart(buf[len(buf)-i]) {
			if !utf8.FullRune(buf[len(buf)-i:]) {
				buf = buf[:len(buf)-i]
			}
			break
		}
	}
	out.Data, out.Next = string(buf), after+int64(len(buf))
	return out, nil
}

// TailStart gives the offset of the first line that starts in the last tail bytes of a log. A line that is longer
// than tail starts at a whole character.
func (l *Logs) TailStart(id string, tail int64) (int64, error) {
	f, err := os.Open(l.path(id))
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= tail {
		return 0, err
	}
	before := st.Size() - tail - 1
	buf := make([]byte, tail+1)
	if _, err := f.ReadAt(buf, before); err != nil && err != io.EOF {
		return 0, err
	}
	i := bytes.IndexByte(buf, '\n') + 1
	if i == 0 || i == len(buf) {
		for i = 1; i < len(buf)-1 && !utf8.RuneStart(buf[i]); i++ {
		}
	}
	return before + int64(i), nil
}

// Tail gives the last lines of the log.
func (l *Logs) Tail(id string, lines int) (string, error) {
	f, err := os.Open(l.path(id))
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	const window = 64 << 10
	off := max(0, st.Size()-window)
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return "", err
	}
	all := strings.Split(strings.TrimRight(strings.ToValidUTF8(string(buf), ""), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n"), nil
}

// Prune deletes the logs that nobody wrote to since before. It gives the number of files.
func (l *Logs) Prune(before time.Time) int {
	files, _ := filepath.Glob(filepath.Join(l.dir, "*.log"))
	n := 0
	for _, p := range files {
		if st, err := os.Stat(p); err == nil && st.ModTime().Before(before) && os.Remove(p) == nil {
			n++
		}
	}
	return n
}
