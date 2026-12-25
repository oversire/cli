package vendors

import (
	"cmp"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/proc"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	probeWait = 5 * time.Second
	probeMax  = 4 << 10
)

// version is a dotted version of a vendor CLI. Nil: none. A missing part is 0: 1.0 equals 1.0.0.
type version []int

// parseVersion reads "0.2.2", "v1.0.12" or "1.2.3-rc1". It drops the text after "-" or "+".
func parseVersion(s string) version {
	s = strings.TrimSpace(s)
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	var v version
	for _, p := range strings.Split(s, ".") {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil
		}
		v = append(v, n)
	}
	return v
}

// findVersion gives the first N.N or N.N.N of the first line that is not empty.
func findVersion(out string) version {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	words := strings.FieldsFunc(line, func(r rune) bool { return r != '.' && (r < '0' || r > '9') })
	for _, w := range words {
		if nums := strings.Split(w, "."); len(nums) >= 2 {
			if v := parseVersion(strings.Join(nums[:min(len(nums), 3)], ".")); v != nil {
				return v
			}
		}
	}
	return nil
}

func (v version) compare(o version) int {
	for i := range max(len(v), len(o)) {
		var a, b int
		if i < len(v) {
			a = v[i]
		}
		if i < len(o) {
			b = o[i]
		}
		if a != b {
			return cmp.Compare(a, b)
		}
	}
	return 0
}

func (v version) String() string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ".")
}

// binary is one copy of a vendor CLI.
type binary struct {
	vendor  string
	cli     *provider.VendorCLI
	path    string // "": no copy
	version version
	source  string  // oversire or path
	own     version // the version of the OverSire copy, also when the PATH copy wins
}

func (b binary) state() string {
	switch floor := parseVersion(b.cli.MinVersion); {
	case b.path == "":
		return "missing"
	case floor != nil && (b.version == nil || b.version.compare(floor) < 0):
		return "old"
	}
	return "ok"
}

func (b binary) row() wire.VendorCLIRow {
	return wire.VendorCLIRow{Provider: b.vendor, Binary: b.cli.Binary, Path: b.path, Version: b.version.String(),
		MinVersion: b.cli.MinVersion, Source: b.source, State: b.state(), OwnVersion: b.own.String()}
}

// prefer takes the OverSire copy first, and the PATH copy only when it is ok and the OverSire copy is not.
func prefer(own, path binary) binary {
	pick := path
	if own.state() == "ok" || (path.state() != "ok" && own.path != "") {
		pick = own
	}
	pick.own = own.version
	return pick
}

// probe is the version of one file.
type probe struct {
	file os.FileInfo
	once sync.Once
	v    version
}

// prober runs `<binary> --version` one time for each file and keeps the result in memory.
type prober struct {
	run     Runner
	environ func(string) string

	mu    sync.Mutex
	files map[string]*probe // by real path
}

func (p *prober) version(ctx context.Context, path string, cli *provider.VendorCLI) version {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil
	}
	info, err := os.Stat(real)
	if err != nil {
		return nil
	}
	p.mu.Lock()
	e := p.files[real]
	// An update of the binary changes one of these.
	if e == nil || !os.SameFile(e.file, info) || e.file.Size() != info.Size() || !e.file.ModTime().Equal(info.ModTime()) {
		if p.files == nil {
			p.files = map[string]*probe{}
		}
		e = &probe{file: info}
		p.files[real] = e
	}
	p.mu.Unlock()
	e.once.Do(func() {
		// A caller that leaves must not keep "no version" for the next caller.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeWait)
		defer cancel()
		exit, err := p.run.Exec(ctx, proc.Cmd{Exe: path, Args: []string{"--version"}, Env: envList(managedEnv(cli, p.environ)),
			MaxStdout: probeMax, MaxStderr: probeMax})
		if err == nil && exit.Code == 0 && !exit.TimedOut {
			if e.v = findVersion(string(exit.Stdout)); e.v == nil {
				e.v = findVersion(string(exit.Stderr))
			}
		}
	})
	return slices.Clone(e.v)
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0)
}
