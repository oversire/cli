//go:build darwin

package verify

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestRunnerBackgroundUsesTaskpolicy(t *testing.T) {
	got := background([]string{"go", "test"})
	if len(got) != 5 || filepath.Base(got[0]) != "taskpolicy" || !reflect.DeepEqual(got[1:], []string{"-b", "--", "go", "test"}) {
		t.Fatalf("got %v", got)
	}
}
