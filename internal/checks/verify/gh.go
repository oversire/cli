package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// GH posts commit statuses. OverSire holds no GitHub token: gh uses its own login.
type GH interface {
	PostStatus(ctx context.Context, repo, sha string, p StatusPost) error
}

// StatusPost is the body of POST repos/<repo>/statuses/<sha>.
type StatusPost struct {
	State       string `json:"state"`
	Context     string `json:"context"`
	Description string `json:"description"`
}

// RunFunc runs a command with stdin (proc.Local.Run).
type RunFunc func(ctx context.Context, exe string, args []string, stdin []byte) (stdout, stderr []byte, err error)

type ghCLI struct{ run RunFunc }

func NewGH(run RunFunc) GH { return ghCLI{run: run} }

// PostStatus sends the body on stdin, so no value of the status goes in argv.
func (g ghCLI) PostStatus(ctx context.Context, repo, sha string, p StatusPost) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, stderr, err := g.run(ctx, "gh", []string{"api", "--method", "POST", "repos/" + repo + "/statuses/" + sha, "--input", "-"}, body)
	if err == nil {
		return nil
	}
	if msg, _, _ := strings.Cut(strings.TrimSpace(string(stderr)), "\n"); msg != "" {
		return errors.New("gh: " + strings.TrimPrefix(msg, "gh: "))
	}
	return fmt.Errorf("gh: %w", err)
}
