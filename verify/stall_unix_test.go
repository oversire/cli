//go:build !windows

package verify

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestParseCPUTime(t *testing.T) {
	ms := time.Millisecond
	for in, want := range map[string]time.Duration{
		"0:18.36":    18*time.Second + 360*ms,
		"61:18.44":   61*time.Minute + 18*time.Second + 440*ms,
		"00:01:05":   time.Minute + 5*time.Second,
		"1-02:03:04": 26*time.Hour + 3*time.Minute + 4*time.Second,
	} {
		if got, ok := parseCPUTime(in); !ok || got != want {
			t.Errorf("%s: %v %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "12", "a:10", "1:2:3:4", "0:61", "x-01:02:03", "-1:00"} {
		if _, ok := parseCPUTime(bad); ok {
			t.Errorf("%q passed", bad)
		}
	}
}

func TestTreeOfHasChildrenAndGroup(t *testing.T) {
	rows := parsePS([]byte(`  1     0     1  61:36.45
  100   50   100   0:01.00
  101  100   100   0:02.00
  102  101   102   0:03.00
  103    1   100   0:04.00
  200    1   200   0:05.00
bad line
`))
	got := treeOf(rows, 100)
	want := TreeCPU{100: time.Second, 101: 2 * time.Second, 102: 3 * time.Second, 103: 4 * time.Second}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for pid, cpu := range want {
		if got[pid] != cpu {
			t.Fatalf("%v", got)
		}
	}
	if treeOf(rows, 999) != nil {
		t.Fatal("a root that is gone")
	}
}

func TestPSSamplerSeesThisProcess(t *testing.T) {
	pid := os.Getpid()
	trees, err := newCPUSampler().Sample(context.Background(), []int{pid, 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := trees[pid][pid]; !ok || len(trees) != 1 {
		t.Fatalf("%v", trees)
	}
}
