package verify

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/checks"
)

func TestSpans(t *testing.T) {
	start := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	// part gives a part with no start time. ms is its duration.
	part := func(name, state string, ms int64) checks.VerifySpan {
		return checks.VerifySpan{Name: name, State: state, DurationMs: ms}
	}
	// at adds the start: the clock gives one second for each line, so line n is at start plus n seconds.
	at := func(p checks.VerifySpan, line int, before time.Duration) checks.VerifySpan {
		when := start.Add(time.Duration(line)*time.Second - before)
		p.StartedAt = &when
		return p
	}
	ms := time.Millisecond
	for _, c := range []struct {
		file string
		want []checks.VerifySpan
	}{
		{"go", []checks.VerifySpan{
			part("github.com/oversire/cli/wire", "passed", 153), part("github.com/oversire/cli/web", "passed", 31),
			part("github.com/oversire/cli/shellcmd", "cached", 0), part("github.com/oversire/cli/ci", "passed", 11862),
		}},
		{"go-failed", []checks.VerifySpan{
			part("github.com/oversire/cli/verify", "failed", 2679), part("github.com/oversire/cli/broken", "failed", 0),
		}},
		{"vitest", []checks.VerifySpan{
			at(part("src/ui/strip.test.ts", "passed", 39), 2, 39*ms), at(part("src/shell/keys.test.ts", "passed", 10), 3, 10*ms),
			at(part("src/ui/roving.test.ts", "passed", 9), 4, 9*ms), at(part("src/shell/router.test.ts", "passed", 10), 5, 10*ms),
			at(part("test/contract.test.ts", "passed", 178), 6, 178*ms),
		}},
		{"vitest-failed", []checks.VerifySpan{
			at(part("src/ui/strip.test.ts", "failed", 41), 1, 41*ms), part("src/broken.test.ts", "failed", 0),
			part("src/later.test.ts", "skipped", 0),
		}},
		{"xctest", []checks.VerifySpan{
			at(part("ContractTests", "passed", 3000), 3, 0), at(part("MirrorBodyFixtureTests", "passed", 1000), 8, 0),
		}},
		{"swift-testing", []checks.VerifySpan{
			at(part("RefTests", "passed", 4000), 2, 0), at(part("Spans of a run", "failed", 2000), 3, 0),
		}},
		{"cargo", []checks.VerifySpan{
			at(part("demo_parts", "failed", 500), 2, 0), at(part("smoke", "passed", 0), 10, 0),
		}},
		{"prefix", []checks.VerifySpan{
			at(part("src/ui/strip.test.ts", "passed", 39), 1, 39*ms), part("github.com/o/r/api", "passed", 1500),
			at(part("test/contract.test.ts", "passed", 178), 3, 178*ms),
		}},
	} {
		t.Run(c.file, func(t *testing.T) {
			data, err := os.ReadFile("testdata/spans/" + c.file + ".txt")
			if err != nil {
				t.Fatal(err)
			}
			clock := start
			s := newSpanReader(func() time.Time { return clock })
			for line := range strings.Lines(string(data)) {
				clock = clock.Add(time.Second)
				s.write([]byte(line))
			}
			if got := s.since(0); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %s\nwant %s", spansText(got), spansText(c.want))
			}
		})
	}

	t.Run("a line in two writes", func(t *testing.T) {
		s := newSpanReader(func() time.Time { return start })
		s.write([]byte("Test Suite 'A' started at 10.\nok  \tpk"))
		first := s.since(0)
		s.write([]byte("g\t1.5s\r\n"))
		want := []checks.VerifySpan{at(part("A", "running", 0), 0, 0), part("pkg", "passed", 1500)}
		if got := s.since(0); len(first) != 1 || !reflect.DeepEqual(got, want) {
			t.Errorf("first %s, then %s", spansText(first), spansText(got))
		}
	})
	t.Run("more than 500 names", func(t *testing.T) {
		s := newSpanReader(func() time.Time { return start })
		for i := range maxSpans + 10 {
			s.write(fmt.Appendf(nil, "ok  \tp%d\t1s\n", i))
		}
		s.write([]byte("FAIL\tp0\t2s\n"))
		if got := s.since(0); len(got) != maxSpans || got[0] != part("p0", "failed", 2000) {
			t.Errorf("%d parts, first %s", len(got), spansText(got[:1]))
		}
	})
}

func spansText(list []checks.VerifySpan) string {
	var out []string
	for _, p := range list {
		when := ""
		if p.StartedAt != nil {
			when = " at " + p.StartedAt.Format("15:04:05.000")
		}
		out = append(out, fmt.Sprintf("{%s %s %d%s}", p.Name, p.State, p.DurationMs, when))
	}
	return strings.Join(out, " ")
}
