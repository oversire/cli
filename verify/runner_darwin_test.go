//go:build darwin

package verify

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestRunnerLowPriorityUsesUtilityClamp(t *testing.T) {
	got := lowPriority([]string{"go", "test"})
	if len(got) != 6 || filepath.Base(got[0]) != "taskpolicy" || !reflect.DeepEqual(got[1:], []string{"-c", "utility", "--", "go", "test"}) {
		t.Fatalf("got %v", got)
	}
}
