package verify

import (
	"regexp"
	"strings"
)

// MaxFailedTests is the most test names that one run keeps.
const MaxFailedTests = 200

var (
	goFail     = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)
	xcFail     = regexp.MustCompile(`(?m)^Test Case '-\[(\S+) (\S+)\]' failed`)
	swiftFail  = regexp.MustCompile(`(?m)^(?:[✘✗] )?Test (.+?) failed`)
	cargoFail  = regexp.MustCompile(`(?m)^test (\S+) \.\.\. FAILED`)
	pytestFail = regexp.MustCompile(`(?m)^FAILED (\S+)`)
	// vitestFail is a line of the failed tests of vitest: a file, and the name of a test of it.
	vitestFail = regexp.MustCompile(`(?m)^(?:\S+(?: \S+)?: )?\s*FAIL\s+(?:\|[^|\n]+\|\s+|\S+  +)?(\S+\.[cm]?[jt]sx?)(?: \[[^\]\n]*\])?( > .+?)?\s*$`)
)

// FailedTests reads the names of the failed tests from the log of a run. tool is the tool name of the run, for example "go test".
// Go, XCTest, swift-testing, Cargo and pytest are known by the tool. Vitest is known for each tool, because a
// script or a package manager starts it.
func FailedTests(tool string, log []byte) []string {
	var names []string
	text := string(log)
	add := func(re *regexp.Regexp, name func(m []string) string) {
		for _, m := range re.FindAllStringSubmatch(text, -1) {
			if n := name(m); n != "" {
				names = append(names, n)
			}
		}
	}
	switch prog, _, _ := strings.Cut(tool, " "); prog {
	case "go":
		add(goFail, func(m []string) string { return m[1] })
	case "swift", "xcodebuild":
		add(xcFail, func(m []string) string { return m[1] + "/" + m[2] })
		add(swiftFail, func(m []string) string {
			if strings.HasPrefix(m[1], "Case ") || strings.HasPrefix(m[1], "Suite ") {
				return ""
			}
			return m[1]
		})
	case "cargo":
		add(cargoFail, func(m []string) string { return m[1] })
	case "pytest":
		add(pytestFail, func(m []string) string { return m[1] })
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = plainLine(l)
	}
	text = strings.Join(lines, "\n")
	add(vitestFail, func(m []string) string { return m[1] + m[2] })
	seen := map[string]bool{}
	out := names[:0]
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	if len(out) > MaxFailedTests {
		out = out[:MaxFailedTests]
	}
	return out
}
