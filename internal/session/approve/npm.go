package approve

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

// scriptText gives the text of the script `name` from the nearest package.json, from dir up to stop.
// pkgDir is the folder of that package.json.
func scriptText(dir, name string, read func(string) ([]byte, error), stop string) (text, pkgDir string, ok bool) {
	if read == nil || dir == "" || stop == "" || dir != stop && !strings.HasPrefix(dir, stop+"/") {
		return "", "", false
	}
	for d := dir; ; d = path.Dir(d) {
		if b, err := read(path.Join(d, "package.json")); err == nil {
			var pkg struct {
				Scripts map[string]string `json:"scripts"`
			}
			if json.Unmarshal(b, &pkg) == nil {
				if t, found := pkg.Scripts[name]; found {
					return t, d, true
				}
			}
			return "", "", false
		}
		if d == stop || d == "/" || d == "." {
			return "", "", false
		}
	}
}

// folderFlag matches a flag that moves the package folder and has its value in the same word.
var folderFlag = regexp.MustCompile(`^(-[CwF].|--(dir|prefix|workspace|cwd|filter)=)`)

// npmScript gives the script that an npm, pnpm, yarn or bun command runs. other is true when
// a flag moves the package folder, so the check cannot find the script.
func npmScript(args []string) (name string, other, ok bool) {
	var pos []string
	for i := 0; i < len(args); i++ {
		x := args[i]
		switch {
		case slices.Contains([]string{"--prefix", "-C", "--dir", "--cwd", "-w", "--workspace", "--filter", "-F"}, x):
			other = true
			i++
		case folderFlag.MatchString(x):
			other = true
		case strings.HasPrefix(x, "-"):
		default:
			pos = append(pos, x)
		}
	}
	switch {
	case len(pos) > 1 && (pos[0] == "run" || pos[0] == "run-script"):
		return pos[1], other, true
	case len(pos) > 0 && slices.Contains([]string{"test", "start", "stop", "restart"}, pos[0]):
		return pos[0], other, true
	}
	return "", other, false
}

// npm reads the scripts that an npm run command starts.
func (a *analyzer) npm(c Command, prefix map[string]string) {
	name, other, ok := npmScript(c.Argv[1:])
	if !ok {
		return
	}
	if other {
		a.unsure("script " + name)
		return
	}
	defer func(posix bool) { a.posix = posix }(a.posix)
	found := false
	for _, n := range []string{"pre" + name, name, "post" + name} {
		text, dir, ok := scriptText(a.dir, n, a.env.ReadFile, a.env.Root)
		if !ok {
			continue
		}
		if n == name {
			found = true
		}
		a.posix = true // npm runs a script with sh
		a.nested(text, dir, a.childVars(prefix), "npm run "+n)
	}
	if !found && strings.HasPrefix(name, "deploy") {
		a.unsure("script " + name)
	}
}
