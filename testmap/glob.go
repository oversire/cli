package testmap

import (
	"errors"
	"regexp"
	"strings"
	"sync"
)

const maxGlob = 200

var globCache sync.Map // glob -> *regexp.Regexp

// MatchGlob tells if path matches glob. Paths and globs use / and start at the repo root.
// ** matches any number of folders, * and ? match in one path part. A glob that ends in / matches all paths in the folder.
func MatchGlob(glob, path string) bool {
	if glob == "" {
		return false
	}
	if re, ok := globCache.Load(glob); ok {
		return re.(*regexp.Regexp).MatchString(path)
	}
	re := compileGlob(glob)
	globCache.Store(glob, re)
	return re.MatchString(path)
}

func compileGlob(glob string) *regexp.Regexp {
	if strings.HasSuffix(glob, "/") {
		glob += "**"
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case c == '*' && i+1 < len(glob) && glob[i+1] == '*':
			i++
			if i+1 < len(glob) && glob[i+1] == '/' {
				i++
				b.WriteString("(?:.*/)?")
			} else {
				b.WriteString(".*")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// CheckGlob refuses a glob that a map cannot hold.
func CheckGlob(glob string) error {
	switch {
	case strings.TrimSpace(glob) == "":
		return errors.New("The glob is empty.")
	case len(glob) > maxGlob:
		return errors.New("The glob has more than 200 characters.")
	case strings.HasPrefix(glob, "/") || len(glob) > 1 && glob[1] == ':':
		return errors.New("The glob " + glob + " is an absolute path. Give a path from the repo root.")
	}
	for _, part := range strings.Split(glob, "/") {
		if part == ".." {
			return errors.New("The glob " + glob + " has '..'.")
		}
	}
	return nil
}

// underFolder tells if path is in the folder dir. Deep: also in its subfolders. dir "." is the root.
func underFolder(path, dir string, deep bool) bool {
	if dir == "." || dir == "" {
		return deep || !strings.Contains(path, "/")
	}
	if path == dir {
		return true // a read of one file
	}
	if !strings.HasPrefix(path, dir+"/") {
		return false
	}
	return deep || !strings.Contains(path[len(dir)+1:], "/")
}
