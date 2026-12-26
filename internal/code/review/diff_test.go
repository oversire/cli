package review

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/code"
)

func TestParseDiff(t *testing.T) {
	t.Parallel()
	long := "@@ -0,0 +1,3005 @@\n" + strings.Repeat("+x\n", 3005)
	tests := []struct {
		name      string
		out       string
		status    code.FileStatus
		oldPath   string
		binary    bool
		truncated bool
		hunks     []DiffHunk
	}{
		{
			name:   "modified",
			status: code.FileModified,
			out: "diff --git a/lib.go b/lib.go\nindex 1..2 100644\n--- a/lib.go\n+++ b/lib.go\n" +
				"@@ -1,3 +1,3 @@ package lib\n package lib\n-func A() {}\n+func B() {}\n \n\\ No newline at end of file\n" +
				"@@ -10 +10,2 @@\n x\n+y\n",
			hunks: []DiffHunk{
				{OldStart: 1, OldLines: 3, NewStart: 1, NewLines: 3, Header: "package lib", Lines: []DiffLine{
					{Kind: DiffCtx, Old: 1, New: 1, Text: "package lib"},
					{Kind: DiffDel, Old: 2, Text: "func A() {}"},
					{Kind: DiffAdd, New: 2, Text: "func B() {}"},
					{Kind: DiffCtx, Old: 3, New: 3, Text: ""},
				}},
				{OldStart: 10, OldLines: 1, NewStart: 10, NewLines: 2, Lines: []DiffLine{
					{Kind: DiffCtx, Old: 10, New: 10, Text: "x"},
					{Kind: DiffAdd, New: 11, Text: "y"},
				}},
			},
		},
		{
			name:   "added",
			status: code.FileAdded,
			out:    "diff --git a/n.txt b/n.txt\nnew file mode 100644\n--- /dev/null\n+++ b/n.txt\n@@ -0,0 +1 @@\n+one\n",
			hunks: []DiffHunk{{OldStart: 0, OldLines: 0, NewStart: 1, NewLines: 1, Lines: []DiffLine{
				{Kind: DiffAdd, New: 1, Text: "one"},
			}}},
		},
		{
			name:   "deleted",
			status: code.FileDeleted,
			out:    "diff --git a/n.txt b/n.txt\ndeleted file mode 100644\n--- a/n.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-one\n",
			hunks: []DiffHunk{{OldStart: 1, OldLines: 1, NewStart: 0, NewLines: 0, Lines: []DiffLine{
				{Kind: DiffDel, Old: 1, Text: "one"},
			}}},
		},
		{
			name:    "renamed",
			status:  code.FileRenamed,
			oldPath: "a.go",
			out:     "diff --git a/a.go b/b.go\nsimilarity index 100%\nrename from a.go\nrename to b.go\n",
			hunks:   []DiffHunk{},
		},
		{
			name:   "binary",
			status: code.FileModified,
			binary: true,
			out:    "diff --git a/i.png b/i.png\nindex 1..2 100644\nBinary files a/i.png and b/i.png differ\n",
			hunks:  []DiffHunk{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := FileDiff{Status: code.FileModified}
			parseDiff(tc.out, &d, MaxDiffLines)
			if d.Status != tc.status || d.OldPath != tc.oldPath || d.Binary != tc.binary || d.Truncated != tc.truncated {
				t.Fatalf("got %+v", d)
			}
			if !reflect.DeepEqual(d.Hunks, tc.hunks) {
				t.Fatalf("hunks\n%+v\n%+v", d.Hunks, tc.hunks)
			}
		})
	}
	t.Run("truncated", func(t *testing.T) {
		var d FileDiff
		parseDiff(long, &d, MaxDiffLines)
		if !d.Truncated || len(d.Hunks[0].Lines) != MaxDiffLines {
			t.Fatalf("truncated %v, %d lines", d.Truncated, len(d.Hunks[0].Lines))
		}
	})
	t.Run("full limit", func(t *testing.T) {
		var d FileDiff
		parseDiff(long, &d, MaxFullDiffLines)
		if d.Truncated || len(d.Hunks[0].Lines) != 3005 {
			t.Fatalf("truncated %v, %d lines", d.Truncated, len(d.Hunks[0].Lines))
		}
		parseDiff("@@ -1,0 +1,20001 @@\n"+strings.Repeat("+x\n", MaxFullDiffLines+1), &d, MaxFullDiffLines)
		if !d.Truncated || len(d.Hunks[0].Lines) != MaxFullDiffLines {
			t.Fatalf("truncated %v, %d lines", d.Truncated, len(d.Hunks[0].Lines))
		}
	})
}

func TestFileDiff(t *testing.T) {
	t.Parallel()
	var d FileDiff
	fileDiff([]byte("a\r\nb\n"), &d, MaxDiffLines)
	want := []DiffHunk{{NewStart: 1, NewLines: 2, Lines: []DiffLine{{Kind: DiffAdd, New: 1, Text: "a"}, {Kind: DiffAdd, New: 2, Text: "b"}}}}
	if d.Binary || !reflect.DeepEqual(d.Hunks, want) {
		t.Fatalf("%+v", d)
	}
	d = FileDiff{}
	fileDiff([]byte("PNG\x00\x01"), &d, MaxDiffLines)
	if !d.Binary || len(d.Hunks) != 0 {
		t.Fatalf("%+v", d)
	}
	d = FileDiff{}
	fileDiff([]byte(strings.Repeat("x\n", MaxDiffLines+1)), &d, MaxDiffLines)
	if !d.Truncated || len(d.Hunks[0].Lines) != MaxDiffLines || d.Hunks[0].NewLines != MaxDiffLines+1 {
		t.Fatalf("truncated %v", d.Truncated)
	}
	d = FileDiff{}
	fileDiff([]byte(strings.Repeat("x\n", MaxFullDiffLines+1)), &d, MaxFullDiffLines)
	if !d.Truncated || len(d.Hunks[0].Lines) != MaxFullDiffLines {
		t.Fatalf("truncated %v", d.Truncated)
	}
}

func TestExcerpt(t *testing.T) {
	t.Parallel()
	d := FileDiff{Hunks: []DiffHunk{{Lines: []DiffLine{
		{Kind: DiffCtx, Old: 1, New: 1, Text: "a"},
		{Kind: DiffDel, Old: 2, Text: "b"},
		{Kind: DiffAdd, New: 2, Text: "B"},
		{Kind: DiffAdd, New: 3, Text: "C"},
	}}}}
	for _, tc := range []struct {
		side     string
		from, to int
		want     string
	}{
		{"new", 1, 2, "a\nB"},
		{"", 2, 3, "B\nC"},
		{"old", 1, 2, "a\nb"},
		{"new", 9, 9, ""},
	} {
		if got := excerpt(d, tc.side, tc.from, tc.to); got != tc.want {
			t.Errorf("%s %d-%d: %q, want %q", tc.side, tc.from, tc.to, got, tc.want)
		}
	}
}

func TestParseNameStatus(t *testing.T) {
	t.Parallel()
	out := "M\x00lib.go\x00A\x00new.go\x00D\x00old.go\x00R087\x00a.go\x00b.go\x00C100\x00x.go\x00y.go\x00T\x00link\x00"
	got := parseNameStatus("app", out)
	want := []ReviewFile{
		{Repo: "app", Path: "lib.go", Status: code.FileModified},
		{Repo: "app", Path: "new.go", Status: code.FileAdded},
		{Repo: "app", Path: "old.go", Status: code.FileDeleted},
		{Repo: "app", Path: "b.go", OldPath: "a.go", Status: code.FileRenamed},
		{Repo: "app", Path: "y.go", Status: code.FileAdded},
		{Repo: "app", Path: "link", Status: code.FileModified},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n%+v\n%+v", got, want)
	}
}

func TestParseLog(t *testing.T) {
	t.Parallel()
	log := "b2\x1f2026-11-01T10:00:00+01:00\x1fSecond\x1fBody\n\nItem: app-3, APP-4\n\x1e\n" +
		"a1\x1f2026-11-01T08:00:00Z\x1fFirst\x1fItem: APP-1\x1e\n"
	commits, newest := parseLog(log)
	want := []ReviewCommit{{SHA: "b2", Subject: "Second", Items: []string{"APP-3", "APP-4"}}, {SHA: "a1", Subject: "First", Items: []string{"APP-1"}}}
	if !reflect.DeepEqual(commits, want) {
		t.Fatalf("%+v", commits)
	}
	if !newest.Equal(time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)) {
		t.Fatal(newest)
	}
}

func TestOrderSort(t *testing.T) {
	t.Parallel()
	got := Order{"agent-binder", "oversire", "cloud", "cli"}.Sort([]string{"cli", "zeta", "oversire", "alpha", "agent-binder"})
	if fmt.Sprint(got) != "[agent-binder oversire cli alpha zeta]" {
		t.Fatal(got)
	}
	if got := Order(nil).Sort([]string{"b", "a"}); fmt.Sprint(got) != "[a b]" {
		t.Fatal(got)
	}
}

func TestValidKey(t *testing.T) {
	t.Parallel()
	for k, ok := range map[string]bool{"OVERSIRE-365": true, "APP_1": true, "app-1": false, "": false, "-A": false, "A/B": false} {
		if validKey(k) != ok {
			t.Errorf("%q", k)
		}
	}
}
