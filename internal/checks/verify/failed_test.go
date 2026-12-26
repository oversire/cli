package verify

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestFailedTests(t *testing.T) {
	cases := []struct {
		tool, log string
		want      []string
	}{
		{"go test", "=== RUN TestA\n--- FAIL: TestA (0.00s)\n    --- FAIL: TestA/sub (0.00s)\nFAIL\n--- FAIL: TestA (0.00s)\n", []string{"TestA", "TestA/sub"}},
		{"swift test", "Test Case '-[CoreTests.RefTests testParse]' failed (0.002 seconds).\nTest Case '-[CoreTests.RefTests testOk]' passed (0.1 seconds).\n", []string{"CoreTests.RefTests/testParse"}},
		{"swift test", "✘ Test parses() failed after 0.001 seconds with 1 issue.\nTest Suite 'All' failed at 12.\nTest Case 'x' failed\n", []string{"parses()"}},
		{"cargo test", "test a::b ... ok\ntest a::c ... FAILED\n", []string{"a::c"}},
		{"pytest", "FAILED tests/test_a.py::test_x - assert 1 == 2\n", []string{"tests/test_a.py::test_x"}},
		{"npm test", "--- FAIL: TestA\nFAILED x\n", nil},
		{"go test", "ok  \tpkg\t0.1s\n", nil},
		{"sh", " \x1b[41m FAIL \x1b[49m src/a.test.ts > sums > adds\r\n FAIL  |web| src/b.test.tsx [ src/b.test.tsx ]\nweb:test:  FAIL  src/c.test.js > runs\n",
			[]string{"src/a.test.ts > sums > adds", "src/b.test.tsx", "src/c.test.js > runs"}},
	}
	for _, c := range cases {
		if got := FailedTests(c.tool, []byte(c.log)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.tool, got, c.want)
		}
	}
	var b strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, "--- FAIL: Test%d (0s)\n", i)
	}
	if got := FailedTests("go test", []byte(b.String())); len(got) != MaxFailedTests {
		t.Errorf("got %d names", len(got))
	}
}
