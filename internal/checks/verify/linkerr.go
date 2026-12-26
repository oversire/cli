package verify

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/internal/core/shellcmd"
)

var linkErrors = [][]byte{ //nolint:gochecknoglobals // a fixed table that no code changes
	[]byte("Undefined symbols"),
	[]byte("symbol(s) not found"),
	[]byte("undefined reference to"),
	[]byte("error: undefined symbol:"),
}

// linkWatch passes the output on and notes a link error in it.
type linkWatch struct {
	w    io.Writer
	tail []byte
	hit  bool
}

func (l *linkWatch) Write(p []byte) (int, error) {
	if !l.hit {
		buf := append(l.tail, p...)
		longest := 0
		for _, m := range linkErrors {
			l.hit = l.hit || bytes.Contains(buf, m)
			longest = max(longest, len(m))
		}
		l.tail = append([]byte(nil), buf[max(0, len(buf)-longest+1):]...)
	}
	return l.w.Write(p)
}

// cleanBuild removes the SwiftPM build folder of a command in a slot. It tells if a folder was there.
// Only a swift command has one. A run in the folder of the user never gets here.
func cleanBuild(argv []string, dir string) bool {
	if tool, _ := shellcmd.Describe(argv); !strings.HasPrefix(tool, "swift") {
		return false
	}
	build := filepath.Join(dir, ".build")
	if _, err := os.Stat(build); err != nil {
		return false
	}
	return os.RemoveAll(build) == nil
}
