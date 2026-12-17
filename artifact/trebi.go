package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/oversire/cli/wire"
)

// Runner runs a command of the machine with stdin and gives its output. proc.Logged has it.
type Runner interface {
	Run(ctx context.Context, exe string, args []string, stdin []byte) ([]byte, []byte, error)
}

// Trebi is the trebi CLI that the daemon runs for the agent. Trebi has its own login, so
// OverSire holds no Trebi token: it runs the CLI of this machine.
type Trebi struct {
	run  Runner
	look func(string) (string, error)
	exe  string
}

// NewTrebi makes the runner of the trebi CLI. look is exec.LookPath in the daemon.
func NewTrebi(run Runner, look func(string) (string, error)) *Trebi {
	return &Trebi{run: run, look: look, exe: "trebi"}
}

// Installed tells if the trebi CLI is on the PATH of this machine.
func (t *Trebi) Installed() bool {
	if t == nil || t.look == nil {
		return false
	}
	_, err := t.look(t.exe)
	return err == nil
}

// TrebiPut is the answer of a Trebi put: the artifact, its version and the link that opens it.
// URL is the chosen link: url, else host_url. HostURL is the host page of the Trebi daemon.
type TrebiPut struct {
	ID      string
	Version int
	URL     string
	HostURL string
}

var (
	errTrebiSave = errors.New("the save has no artifact id or version")
	errTrebiLink = errors.New("the link has no url")
)

// trebiNotInstalled is the answer when the trebi CLI is not on the PATH of this machine.
type trebiNotInstalled struct{}

func (trebiNotInstalled) Error() string { return "The trebi CLI is not installed." }

// trebiAnswerError says that the answer of the trebi CLI is not the JSON that OverSire reads.
type trebiAnswerError struct{ err error }

func (e trebiAnswerError) Error() string { return "The trebi answer is not valid: " + e.err.Error() }
func (e trebiAnswerError) Unwrap() error { return e.err }

// Put saves dir as a new version of the Trebi artifact name and gives its link. base is the
// version that the save starts from: 0 makes a new artifact that the agent owns. Errors: the
// trebi CLI is not installed; the stderr tail of a failed command; the answer is not valid.
func (t *Trebi) Put(ctx context.Context, name, dir string, base int, note string) (TrebiPut, error) {
	if !t.Installed() {
		return TrebiPut{}, trebiNotInstalled{}
	}
	args := []string{"artifact", "put", name, "--dir", dir, "--mode", "replace"}
	if base > 0 {
		args = append(args, "--base", strconv.Itoa(base))
	} else {
		args = append(args, "--owner", "agent:oversire")
	}
	args = append(args, "--note", note, "--json")
	out, errOut, err := t.run.Run(ctx, t.exe, args, nil)
	if err != nil {
		return TrebiPut{}, stderrTail(errOut, err)
	}
	var saved struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			N int `json:"n"`
		} `json:"version"`
	}
	if err := json.Unmarshal(out, &saved); err != nil {
		return TrebiPut{}, trebiAnswerError{err}
	}
	if saved.Artifact.ID == "" || saved.Version.N < 1 {
		return TrebiPut{}, trebiAnswerError{errTrebiSave}
	}
	out, errOut, err = t.run.Run(ctx, t.exe, []string{"artifact", "link", saved.Artifact.ID, "--json"}, nil)
	if err != nil {
		return TrebiPut{}, stderrTail(errOut, err)
	}
	var link struct {
		URL     string `json:"url"`
		HostURL string `json:"host_url"`
	}
	if err := json.Unmarshal(out, &link); err != nil {
		return TrebiPut{}, trebiAnswerError{err}
	}
	if link.URL == "" && link.HostURL == "" {
		return TrebiPut{}, trebiAnswerError{errTrebiLink}
	}
	put := TrebiPut{ID: saved.Artifact.ID, Version: saved.Version.N, URL: link.URL, HostURL: link.HostURL}
	if put.URL == "" {
		put.URL = link.HostURL
	}
	return put, nil
}

// stderrTail gives the error of a failed command: the last line of its stderr, else the error.
func stderrTail(stderr []byte, err error) error {
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			if len(s) > 300 {
				s = "…" + s[len(s)-299:]
			}
			return errors.New(s)
		}
	}
	return err
}

// publishTrebi runs the Trebi CLI for the agent: put, then link. The bundle stays in the store of
// the daemon; Trebi keeps its own copy. A failure keeps the version and gives the reason.
func (s *Service) publishTrebi(ctx context.Context, rec *Record, version int) wire.ArtifactCopy {
	copy := wire.ArtifactCopy{Target: "trebi", Version: version, At: s.now().UTC()}
	base := 0
	if rec.Trebi != nil {
		base = rec.Trebi.Version
	}
	dir := filepath.Join(s.root, "store", ID(rec.Key, rec.Name), strconv.Itoa(version))
	put, err := s.trebi.Put(ctx, strings.ToLower(rec.Key)+"-"+rec.Name, dir, base, fmt.Sprintf("%s v%d", rec.Key, version))
	if err != nil {
		copy.State, copy.Reason = wire.ArtifactFailed, err.Error()
		return copy
	}
	copy.State, copy.URL = wire.ArtifactPublished, put.URL
	rec.Trebi = &TrebiCopy{ID: put.ID, Version: put.Version}
	return copy
}
