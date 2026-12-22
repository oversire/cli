package verify

import "testing"

func TestHidesExit(t *testing.T) {
	for _, c := range []struct {
		argv   []string
		hidden bool
	}{
		{[]string{"go", "test", "./..."}, false},
		{[]string{"sh", "test.sh"}, false},
		{[]string{"sh", "-c", "go test ./..."}, false},
		{[]string{"sh", "-c", "go vet ./... && go test ./..."}, false},
		{[]string{"sh", "-c", "cd a; go test ./..."}, false},
		{[]string{"sh", "-c", "echo a | cat; go test ./... 2>&1"}, false},
		{[]string{"sh", "-c", "go test ./... | tail"}, true},
		{[]string{"/bin/bash", "-c", "go test ./... |& tail"}, true},
		{[]string{"env", "A=1", "bash", "-lc", "(cd a && go test ./...) | tail"}, true},
		{[]string{"sh", "-c", "{ go test ./...; } | tail"}, true},
		{[]string{"sh", "-c", "go test ./...; echo EXIT=$?"}, true},
		{[]string{"sh", "-c", "go test ./...\necho done"}, true},
		{[]string{"sh", "-c", "go test ./... || true"}, true},
		{[]string{"sh", "-c", "go test ./... &"}, true},
		{[]string{"sh", "-c", "go test ./a && go test ./b | tail"}, true},
		{[]string{"sh", "-c", "go test ./...; exit 0"}, true},
		{[]string{"sh", "-c", "go test ./... || exit 1"}, false},
		{[]string{"sh", "-c", "go test ./... > log; rc=$?; tail log; exit $rc"}, false},
		{[]string{"bash", "-c", "set -o pipefail; go test ./... | tail"}, false},
		{[]string{"bash", "-o", "pipefail", "-c", "go test ./... | tail"}, false},
		{[]string{"bash", "-euo", "pipefail", "-c", "go test ./... | tail; echo ok"}, false},
		{[]string{"bash", "-c", "set -e; go test ./...; echo ok"}, false},
		{[]string{"bash", "-c", "set -e; go test ./... && echo a; echo b"}, true},
		{[]string{"sh", "-c", "go test $(go list ./... | grep -v e2e)"}, false},
		{[]string{"sh", "-c", "go test $(go list ./...) -count=1"}, false},
		{[]string{"sh", "-c", "go test $(go list ./...) | tail"}, true},
		{[]string{"sh", "-c", "ls | tail; echo ok"}, false},
	} {
		if tool, hidden := HidesExit(c.argv); hidden != c.hidden || hidden && tool != "go test" {
			t.Errorf("%q: got %q %v, want %v", c.argv, tool, hidden, c.hidden)
		}
	}
}
