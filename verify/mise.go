package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/proc"
)

// ErrMiseUntrusted means that mise refused a config file of the repo because the file is not trusted.
var ErrMiseUntrusted = errors.New("mise does not trust a config file")

// MiseTool is one tool version that mise lists. Source is the path of the config file that asks for it.
type MiseTool struct {
	Name, Version, Requested, Source string
	Installed                        bool
}

// Mise reads the tool versions of the mise CLI.
type Mise interface {
	// Current gives the tools that the config files above dir ask for. root is the repo root: mise trusts the files below it.
	Current(ctx context.Context, root, dir string) ([]MiseTool, error)
	// Installed gives each tool version that is installed.
	Installed(ctx context.Context) ([]MiseTool, error)
	// BinPaths gives the bin folders of one installed version. An empty list means that the version is not installed.
	BinPaths(ctx context.Context, tool, version string) ([]string, error)
	// Install runs `mise install tool@version` and gives its output. The caller sets the limit with ctx.
	Install(ctx context.Context, tool, version string) (string, error)
	// Version gives the version of mise.
	Version(ctx context.Context) (string, error)
}

// ExecMise runs the mise binary Bin.
type ExecMise struct{ Bin string }

// FindMise finds mise in the PATH, then in the usual install folders.
func FindMise() (Mise, bool) {
	if p, err := proc.LookPath("mise"); err == nil {
		return ExecMise{Bin: p}, true
	}
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = slices.Insert(dirs, 0, filepath.Join(home, ".local", "bin"))
	}
	for _, d := range dirs {
		p := filepath.Join(d, "mise")
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return ExecMise{Bin: p}, true
		}
	}
	return nil, false
}

func (m ExecMise) Current(ctx context.Context, root, dir string) ([]MiseTool, error) {
	env := os.Environ()
	trust := root
	if old := os.Getenv("MISE_TRUSTED_CONFIG_PATHS"); old != "" {
		trust = old + string(os.PathListSeparator) + root
	}
	env = append(env, "MISE_TRUSTED_CONFIG_PATHS="+trust)
	return m.list(ctx, dir, env, "--current")
}

func (m ExecMise) Installed(ctx context.Context) ([]MiseTool, error) {
	return m.list(ctx, os.TempDir(), nil, "--installed")
}

func (m ExecMise) BinPaths(ctx context.Context, tool, version string) ([]string, error) {
	out, err := ExecRunIn(ctx, os.TempDir(), nil, m.Bin, "bin-paths", tool+"@"+version)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			paths = append(paths, l)
		}
	}
	return paths, nil
}

func (m ExecMise) Install(ctx context.Context, tool, version string) (string, error) {
	return proc.Output(ctx, os.TempDir(), nil, m.Bin, "install", tool+"@"+version)
}

func (m ExecMise) Version(ctx context.Context) (string, error) {
	return ExecRunIn(ctx, os.TempDir(), nil, m.Bin, "--version")
}

func (m ExecMise) list(ctx context.Context, dir string, env []string, flag string) ([]MiseTool, error) {
	out, err := ExecRunIn(ctx, dir, env, m.Bin, "ls", flag, "--json")
	if err != nil {
		if strings.Contains(err.Error(), "not trusted") {
			return nil, fmt.Errorf("%w: %v", ErrMiseUntrusted, err)
		}
		return nil, err
	}
	var raw map[string][]struct {
		Version   string `json:"version"`
		Requested string `json:"requested_version"`
		Installed bool   `json:"installed"`
		Source    struct {
			Path string `json:"path"`
		} `json:"source"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("mise gave no JSON: %w", err)
	}
	var tools []MiseTool
	for name, vs := range raw {
		for _, v := range vs {
			tools = append(tools, MiseTool{Name: name, Version: v.Version, Requested: v.Requested, Source: v.Source.Path, Installed: v.Installed})
		}
	}
	slices.SortFunc(tools, func(a, b MiseTool) int { return strings.Compare(a.Name+"\x00"+a.Version, b.Name+"\x00"+b.Version) })
	return tools, nil
}
