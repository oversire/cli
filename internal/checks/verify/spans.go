package verify

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/checks"
)

// The most parts that one run keeps, and the longest line that can name one.
const (
	maxSpans    = 500
	maxSpanLine = 8 << 10
)

var (
	ansiCode   = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	taskPrefix = regexp.MustCompile(`^\S+(?: \S+)?: `) // turbo "web:test: ", pnpm "apps/web test: "

	goSpan     = regexp.MustCompile(`^(ok|FAIL)\s+(\S+)(?:\s+(\d+(?:\.\d+)?s)\b|\s+(\(cached\))|\s+\[(?:build|setup) failed\])`)
	vitestSpan = regexp.MustCompile(`^\s*([✓❯×↓])\s+(?:.*?\s)?(\S+\.[cm]?[jt]sx?)\s+\(\d+ tests?\b[^)]*\)(?:\s+(\d+)ms)?`)
	xcSpan     = regexp.MustCompile(`^Test Suite '(.+)' (started|passed|failed) at `)
	swiftSpan  = regexp.MustCompile(`^[^\sA-Za-z0-9]+\s+Suite (.+?) (started\.|passed after |failed after )`)
	cargoRun   = regexp.MustCompile(`^\s*Running .*\((?:\S*/)?target/(?:\S*/)?([^/\s]+?)(?:-[0-9a-f]{8,})?(?:\.exe)?\)$`)
	cargoEnd   = regexp.MustCompile(`^test result: (ok|FAILED)\..* finished in (\d+(?:\.\d+)?s)`)
)

// plainLine gives a line of output with no color codes and no line end.
func plainLine(line string) string {
	return strings.TrimRight(ansiCode.ReplaceAllString(line, ""), "\r")
}

// spanReader makes the parts of a run from the lines of its log. It tries each pattern on each line, because one
// script can run many tools.
type spanReader struct {
	now func() time.Time

	mu    sync.Mutex
	off   int64  // the bytes of the log that it read
	line  []byte // the line that has no end yet
	list  []checks.VerifySpan
	at    []int64 // for each part, the log offset of its last change
	index map[string]int
	cargo string // the cargo target that runs
}

func newSpanReader(now func() time.Time) *spanReader {
	return &spanReader{now: now, index: map[string]int{}}
}

func (s *spanReader) write(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.line = append(s.line, p...)
	for {
		i := bytes.IndexByte(s.line, '\n')
		if i < 0 {
			break
		}
		s.off += int64(i + 1)
		line := plainLine(string(s.line[:i]))
		s.line = s.line[i+1:]
		if !s.read(line) {
			if prefix := taskPrefix.FindString(line); prefix != "" {
				s.read(line[len(prefix):])
			}
		}
	}
	if len(s.line) > maxSpanLine {
		s.off += int64(len(s.line))
		s.line = nil
	}
}

// read tells if a line names a part.
func (s *spanReader) read(line string) bool {
	if m := goSpan.FindStringSubmatch(line); m != nil {
		sp := checks.VerifySpan{Name: m[2], State: checks.SpanPassed, DurationMs: millis(m[3])}
		if m[4] != "" {
			sp.State = checks.SpanCached
		}
		if m[1] == "FAIL" {
			sp.State = checks.SpanFailed
		}
		s.put(sp)
		return true
	}
	if m := vitestSpan.FindStringSubmatch(line); m != nil {
		sp := checks.VerifySpan{Name: m[2], State: checks.SpanFailed}
		switch m[1] {
		case "✓":
			sp.State = checks.SpanPassed
		case "↓":
			sp.State = checks.SpanSkipped
		}
		if ms, err := strconv.ParseInt(m[3], 10, 64); err == nil {
			start := s.now().Add(-time.Duration(ms) * time.Millisecond)
			sp.StartedAt, sp.DurationMs = &start, ms
		}
		s.put(sp)
		return true
	}
	if m := xcSpan.FindStringSubmatch(line); m != nil {
		if name := m[1]; name != "All tests" && name != "Selected tests" && !strings.HasSuffix(name, ".xctest") {
			s.suite(name, m[2])
		}
		return true
	}
	if m := swiftSpan.FindStringSubmatch(line); m != nil {
		what, _, _ := strings.Cut(m[2], " ")
		s.suite(strings.Trim(m[1], `"`), strings.TrimSuffix(what, "."))
		return true
	}
	if m := cargoRun.FindStringSubmatch(line); m != nil {
		s.cargo = m[1]
		s.suite(m[1], "started")
		return true
	}
	if m := cargoEnd.FindStringSubmatch(line); m != nil {
		s.endCargo(m[1], millis(m[2]))
		return true
	}
	return false
}

// endCargo ends the part of the cargo binary that runs, with its result.
func (s *spanReader) endCargo(result string, ms int64) {
	i, ok := s.index[s.cargo]
	if !ok {
		return
	}
	sp := s.list[i]
	sp.State, sp.DurationMs = checks.SpanFailed, ms
	if result == "ok" {
		sp.State = checks.SpanPassed
	}
	s.put(sp)
	s.cargo = ""
}

// millis reads a duration such as "1.23s". Other text gives 0.
func millis(text string) int64 {
	d, _ := time.ParseDuration(text)
	return d.Milliseconds()
}

// suite takes the start or the end of a part whose times come from the line times. what is started, passed or failed.
func (s *spanReader) suite(name, what string) {
	now := s.now()
	if what == "started" {
		s.put(checks.VerifySpan{Name: name, State: checks.SpanRunning, StartedAt: &now})
		return
	}
	sp := checks.VerifySpan{Name: name, State: what} // passed and failed are states too
	if i, ok := s.index[name]; ok && s.list[i].StartedAt != nil {
		sp.StartedAt = s.list[i].StartedAt
		sp.DurationMs = now.Sub(*sp.StartedAt).Milliseconds()
	}
	s.put(sp)
}

// put adds a part, or replaces the part with its name.
func (s *spanReader) put(sp checks.VerifySpan) {
	i, ok := s.index[sp.Name]
	if !ok {
		if len(s.list) == maxSpans {
			return
		}
		i = len(s.list)
		s.index[sp.Name] = i
		s.list, s.at = append(s.list, sp), append(s.at, 0)
	}
	s.list[i], s.at[i] = sp, s.off
}

// since gives the parts that changed after the log offset after. 0 gives all.
func (s *spanReader) since(after int64) []checks.VerifySpan {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []checks.VerifySpan
	for i, sp := range s.list {
		if s.at[i] > after {
			out = append(out, sp)
		}
	}
	return out
}
