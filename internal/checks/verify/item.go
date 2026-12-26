package verify

import (
	"path/filepath"
	"regexp"
	"strings"
)

var (
	itemKeyRE    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*-[0-9]+$`)
	itemBranchRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]*-[0-9]+)(?:[/-]|$)`)
)

// runItem gives the item of a run: the .wt/<key> folder, else the <key>/ or <key>- branch, else the item of the session.
func runItem(dir, branch, session string) string {
	parts := strings.Split(filepath.ToSlash(dir), "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == ".wt" && itemKeyRE.MatchString(parts[i+1]) {
			return strings.ToUpper(parts[i+1])
		}
	}
	if m := itemBranchRE.FindStringSubmatch(branch); m != nil {
		return strings.ToUpper(m[1])
	}
	return strings.ToUpper(strings.TrimSpace(session))
}
