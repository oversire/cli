//go:build !windows

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// LogRotator keeps the log of the service small. launchd opens the log for the daemon, so the daemon
// cannot close it. It moves the full file to Path.1 and puts a new file on its own stdout and stderr.
type LogRotator struct {
	Path  string
	Max   int64
	Keep  int
	Fds   []int
	Every time.Duration
	Log   *slog.Logger
}

func NewLogRotator(path string, log *slog.Logger) *LogRotator {
	return &LogRotator{Path: path, Max: 16 << 20, Keep: 2, Fds: []int{1, 2}, Every: 10 * time.Minute, Log: log}
}

// Rotate moves the log when it is at Max or larger. It does nothing when the first fd does not write to Path:
// a terminal, a pipe, or a file that another tool moved.
func (r *LogRotator) Rotate() (bool, error) {
	var fd, path unix.Stat_t
	if err := unix.Fstat(r.Fds[0], &fd); err != nil || fd.Mode&unix.S_IFMT != unix.S_IFREG {
		return false, nil
	}
	if err := unix.Stat(r.Path, &path); err != nil || fd.Dev != path.Dev || fd.Ino != path.Ino {
		return false, nil
	}
	if fd.Size < r.Max {
		return false, nil
	}
	for k := r.Keep - 1; k >= 1; k-- {
		if err := os.Rename(r.name(k), r.name(k+1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("rotate the log: move %s: %w", r.name(k), err)
		}
	}
	if err := os.Rename(r.Path, r.name(1)); err != nil {
		return false, fmt.Errorf("rotate the log: move %s: %w", r.Path, err)
	}
	f, err := os.OpenFile(r.Path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return false, fmt.Errorf("rotate the log: open %s: %w", r.Path, err)
	}
	defer f.Close()
	for _, n := range r.Fds {
		if err := unix.Dup2(int(f.Fd()), n); err != nil {
			return false, fmt.Errorf("rotate the log: dup2 onto fd %d: %w", n, err)
		}
	}
	if err := r.cut(r.name(1)); err != nil {
		return true, fmt.Errorf("rotate the log: cut %s: %w", r.name(1), err)
	}
	return true, nil
}

// Run rotates at the start and then each Every, until ctx ends.
func (r *LogRotator) Run(ctx context.Context) error {
	t := time.NewTicker(r.Every)
	defer t.Stop()
	for {
		if ok, err := r.Rotate(); err != nil {
			r.Log.WarnContext(ctx, "log rotate", "err", err)
		} else if ok {
			r.Log.InfoContext(ctx, "log rotated", "old", r.name(1))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (r *LogRotator) name(k int) string { return r.Path + "." + strconv.Itoa(k) }

// cut keeps only the last Max bytes of a file that is larger than 4 × Max, from the start of a line.
func (r *LogRotator) cut(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 4*r.Max {
		return err
	}
	buf := make([]byte, r.Max)
	if _, err := f.ReadAt(buf, st.Size()-r.Max); err != nil && err != io.EOF {
		return err
	}
	if i := bytes.IndexByte(buf, '\n'); i >= 0 {
		buf = buf[i+1:]
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
