package verify

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const (
	maxLinkUp = 2  // a link can be at most this many folders above the repo
	maxLinks  = 16 // linked repos in one run on another machine
)

// SlotLayout tells where each checkout of a run with links goes in the slot root on the member.
type SlotLayout struct {
	Main  string     // the slash path of the main checkout; "." when there are no links
	Links []SlotLink // sorted by Path
}

// SlotLink is a linked repo and its place in the slot root.
type SlotLink struct {
	LinkedRepo
	Path string // the slash path in the slot root
}

// slotFault tells why a slot cannot hold the link, which name names. nil: it can.
func (l LinkedRepo) slotFault(name string) error {
	switch {
	case l.State == LinkMissing:
		return fmt.Errorf("The link %s does not exist.", name) //nolint:staticcheck // a person reads the text
	case l.State != LinkRepo:
		return fmt.Errorf("The link %s is not in a git repo.", name) //nolint:staticcheck // a person reads the text
	case l.Top == "":
		return fmt.Errorf("The link %s goes through a symlink in its repo.", name) //nolint:staticcheck // a person reads the text
	case !l.Named:
		return fmt.Errorf("The link %s has no origin remote.", name) //nolint:staticcheck // a person reads the text
	case !validRepoPath(l.Repo):
		return fmt.Errorf("The repo name %s of the link %s is not valid on another machine.", l.Repo, name) //nolint:staticcheck // a person reads the text
	case l.Head == "":
		return fmt.Errorf("The repo of the link %s has no commit.", name) //nolint:staticcheck // a person reads the text
	}
	return nil
}

// slotLayout puts each link at the same relative path to the main repo as on this machine.
// The error text tells why the run stays here.
func slotLayout(root string, links []LinkedRepo) (SlotLayout, error) {
	if len(links) == 0 {
		return SlotLayout{Main: "."}, nil
	}
	rel := func(p string) string {
		if r, err := filepath.Rel(root, p); err == nil {
			return filepath.ToSlash(r)
		}
		return filepath.ToSlash(p)
	}
	sorted := slices.Clone(links)
	slices.SortFunc(sorted, func(a, b LinkedRepo) int { return strings.Compare(a.Path, b.Path) })
	type reach struct {
		l   LinkedRepo
		top string // slash Rel(root, Top)
		up  int
	}
	var reaches []reach
	seen := map[string]bool{}
	for _, l := range sorted {
		name := rel(l.Path)
		if err := l.slotFault(name); err != nil {
			return SlotLayout{}, err
		}
		if seen[l.Top] {
			continue
		}
		seen[l.Top] = true
		top := rel(l.Top)
		segs := strings.Split(top, "/")
		up := 0
		for up < len(segs) && segs[up] == ".." {
			up++
		}
		switch {
		case up > maxLinkUp:
			return SlotLayout{}, fmt.Errorf("The link %s is more than two folders up.", name) //nolint:staticcheck // a person reads the text
		case up == 0 || up == len(segs):
			return SlotLayout{}, fmt.Errorf("The link %s holds the repo.", name) //nolint:staticcheck // a person reads the text
		}
		reaches = append(reaches, reach{l, top, up})
	}
	if len(reaches) > maxLinks {
		return SlotLayout{}, fmt.Errorf("The run has more than %d linked repos.", maxLinks) //nolint:staticcheck // a person reads the text
	}
	base := root
	for range slices.MaxFunc(reaches, func(a, b reach) int { return a.up - b.up }).up {
		base = filepath.Dir(base)
	}
	mainDir, _ := filepath.Rel(base, root) // base is above root
	lay := SlotLayout{Main: filepath.ToSlash(mainDir)}
	paths, names := []string{lay.Main}, map[string]string{lay.Main: "."}
	for _, r := range reaches {
		p := path.Clean(lay.Main + "/" + r.top)
		lay.Links = append(lay.Links, SlotLink{LinkedRepo: r.l, Path: p})
		paths, names[p] = append(paths, p), rel(r.l.Path)
	}
	if a, b, found := overlapping(paths); found {
		return SlotLayout{}, fmt.Errorf("The links %s and %s overlap.", names[a], names[b]) //nolint:staticcheck // a person reads the text
	}
	slices.SortFunc(lay.Links, func(a, b SlotLink) int { return strings.Compare(a.Path, b.Path) })
	return lay, nil
}

// validRepoPath is true when the owner and the name of repo are valid folder names on a target.
func validRepoPath(repo string) bool {
	owner, name := repoPath(repo)
	return repo != "" && segmentRe.MatchString(owner) && segmentRe.MatchString(name)
}

// overlapping finds two slash paths that are equal, or where one is inside the other. It ignores the case: a Mac folder name does not.
func overlapping(paths []string) (a, b string, found bool) {
	inside := func(child, parent string) bool {
		return parent == "." || strings.HasPrefix(child, parent+"/")
	}
	for i, p := range paths {
		for _, q := range paths[i+1:] {
			lp, lq := strings.ToLower(p), strings.ToLower(q)
			if lp == lq || inside(lp, lq) || inside(lq, lp) {
				return p, q, true
			}
		}
	}
	return "", "", false
}
