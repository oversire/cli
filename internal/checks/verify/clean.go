package verify

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/internal/core/store"
)

const (
	cacheLimit = 60 << 30         // the size of the Go build cache after a clean
	cacheTight = 20 << 30         // the same, when less than 1/10 of its disk is free
	cacheKeep  = 2 * time.Hour    // a younger file stays: a run can use it now
	cleanEvery = 30 * time.Minute // go trims only the files that no run used for 5 days
	cleanWait  = 5 * time.Second  // a refusal waits this long for a clean, in the 10 s of the call that asks
	diskMin    = 5 << 30          // with less free, or less than 1/50, a machine takes no run of another machine
)

// diskFullEnd ends the refusal of a machine with little disk. The run can move there later.
const diskFullEnd = " is almost full."

// cacheDir is the name of a folder of the Go build cache that holds its files.
var cacheDir = regexp.MustCompile(`^[0-9a-f]{2}$`)

// Cleaner keeps the Go build cache of this machine small, and tells when a disk is almost full.
type Cleaner struct {
	disk  string // a folder on the disk of the slots
	log   *slog.Logger
	env   func() []string // the env of a run; a test swaps it
	space func(dir string) (free, total uint64, err error)

	last    time.Time // of tick
	wasFull bool      // of tick

	mu      sync.Mutex
	cache   string        // GOCACHE as the last clean read it
	running chan struct{} // closed at the end of the clean that runs; nil: no clean runs
}

// NewCleaner makes the cleaner of this machine. disk is a folder on the disk of the slots.
func NewCleaner(disk string, log *slog.Logger) *Cleaner {
	return &Cleaner{disk: disk, log: log, env: os.Environ, space: store.Space}
}

// tick starts a clean each cleanEvery, and one when a disk gets almost full. Only Broker.Run calls it.
func (c *Cleaner) tick(ctx context.Context, wg *sync.WaitGroup, now time.Time) {
	full := c.full()
	if now.Sub(c.last) >= cleanEvery || full && !c.wasFull {
		c.last = now
		c.start(ctx, wg)
	}
	c.wasFull = full
}

// start runs one clean, or joins the clean that runs now. The channel closes at its end. ctx stops the clean.
func (c *Cleaner) start(ctx context.Context, wg *sync.WaitGroup) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running != nil {
		return c.running
	}
	done := make(chan struct{})
	c.running = done
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.clean(ctx)
		c.mu.Lock()
		c.running = nil
		c.mu.Unlock()
		close(done)
	}()
	return done
}

// full tells that the disk of the slots or of the Go cache has little free space.
func (c *Cleaner) full() bool {
	c.mu.Lock()
	cache := c.cache
	c.mu.Unlock()
	return slices.ContainsFunc([]string{c.disk, cache}, func(dir string) bool {
		free, total, err := c.space(dir) // no cache: the error of "" is not a full disk
		return err == nil && (free < diskMin || free < total/50)
	})
}

// goCache asks go for the folder of its build cache. "": there is no go, or the cache is off.
func (c *Cleaner) goCache(ctx context.Context) string {
	env := c.env()
	exe, err := proc.LookPathIn("go", proc.EnvValue(env, "PATH"))
	if err != nil {
		return ""
	}
	out, err := ExecRunIn(ctx, "", env, exe, "env", "GOCACHE")
	if err != nil {
		c.log.WarnContext(ctx, "verify: cannot find the Go build cache, so it is not cleaned", "err", err)
		return ""
	}
	if dir := strings.TrimSpace(out); filepath.IsAbs(dir) {
		return dir
	}
	return ""
}

type cacheFile struct {
	path string
	size int64
	at   time.Time
}

// cacheFiles gives the files of a Go build cache and their total size. It reads only the folders 00 to ff, and it gives
// only the regular files there. Thus a folder that is not a Go cache gives nothing, and no symlink leads out.
func cacheFiles(dir string) (files []cacheFile, total int64) {
	subs, _ := os.ReadDir(dir) // no folder: no files
	for _, sub := range subs {
		if !sub.IsDir() || !cacheDir.MatchString(sub.Name()) {
			continue
		}
		entries, _ := os.ReadDir(filepath.Join(dir, sub.Name()))
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				files = append(files, cacheFile{filepath.Join(dir, sub.Name(), e.Name()), info.Size(), info.ModTime()})
				total += info.Size()
			}
		}
	}
	return files, total
}

// clean removes the oldest files of the Go build cache until the cache is in its limit.
func (c *Cleaner) clean(ctx context.Context) {
	dir := c.goCache(ctx)
	c.mu.Lock()
	c.cache = dir
	c.mu.Unlock()
	if dir == "" {
		return
	}
	began := time.Now()
	files, total := cacheFiles(dir)
	limit := int64(cacheLimit)
	if free, size, err := c.space(dir); err == nil && free < size/10 {
		limit = cacheTight
	}
	slices.SortFunc(files, func(a, b cacheFile) int { return a.at.Compare(b.at) })
	removed, freed := 0, int64(0)
	for _, f := range files {
		if total-freed <= limit || began.Sub(f.at) < cacheKeep || ctx.Err() != nil {
			break
		}
		if os.Remove(f.path) == nil {
			removed, freed = removed+1, freed+f.size
		}
	}
	if removed > 0 {
		c.log.InfoContext(ctx, "verify: cleaned the Go build cache", "files", removed, "bytes", freed, "ms", time.Since(began).Milliseconds())
	}
}

// diskFull gives the reason that this machine takes no run of another machine, or "".
func (b *Broker) diskFull() string {
	if b.Cleaner == nil || !b.Cleaner.full() {
		return ""
	}
	return "The disk of " + b.o.Machine + diskFullEnd
}

// makeRoom is diskFull after one clean of the Go cache.
func (b *Broker) makeRoom(ctx context.Context) string {
	if b.diskFull() == "" {
		return ""
	}
	select {
	case <-b.Cleaner.start(b.base, &b.wg):
	case <-b.after(cleanWait):
	case <-ctx.Done():
	}
	return b.diskFull()
}
