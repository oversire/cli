package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/session"
)

// The timeout of feedback wait is 2 h, and 24 h at most. The daemon holds one call for 25 s. A daemon that does not
// answer gets new tries for a minute.
const (
	defaultFeedbackTimeout = 2 * time.Hour
	maxFeedbackTimeout     = 24 * time.Hour
	maxDaemonWait          = 25 * time.Second
	feedbackRetryFor       = time.Minute
)

// exitFeedbackTimeout is the exit code of feedback wait at its end. 3 is no daemon in the artifact family.
const exitFeedbackTimeout = 5

// artifactFeedback runs `oversire artifact feedback <wait|show>`.
func (c *cli) artifactFeedback(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return &exitError{2, errors.New(artifactUsage)}
	}
	switch args[0] {
	case "wait":
		return c.artifactFeedbackWait(ctx, args[1:])
	case "show":
		return c.artifactFeedbackShow(ctx, args[1:])
	}
	return &exitError{2, fmt.Errorf("unknown artifact feedback command %q\n%s", args[0], artifactUsage)}
}

// artifactFeedbackWait runs `oversire artifact feedback wait <id|name> [--timeout 2h] [--session S] [--json]`. It
// blocks until a batch of comments comes for the session of the caller, then prints its message. Without --session,
// the session is the agent session that runs the command. The daemon holds each call for 25 s at most, so the command
// calls it again until the timeout. At the end of the timeout it prints a line and exits 5.
func (c *cli) artifactFeedbackWait(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact feedback wait")
	timeout := f.fs.String("timeout", defaultFeedbackTimeout.String(), "how long to wait for feedback, 24h at most")
	pos, err := f.parse(args)
	wait, parseErr := time.ParseDuration(*timeout)
	if err != nil || len(pos) != 1 || wait <= 0 || wait > maxFeedbackTimeout {
		return f.usage(artifactUsage, cmp.Or(err, parseErr))
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	as := c.agentSession()
	in := artifact.ArtifactFeedbackWait{Session: cmp.Or(*f.session, as.id), Harness: cmp.Or(*f.harness, as.harness)}
	page, err := d.nextFeedback(ctx, pos[0], in, time.Now().Add(wait), c.waits.floor)
	if err != nil {
		return err
	}
	if len(page.Batches) == 0 {
		if _, err := fmt.Fprintf(c.out, "No feedback on %s in %s.\n", pos[0], wait); err != nil {
			return err
		}
		return &exitError{exitFeedbackTimeout, errSilent}
	}
	if *f.json {
		return c.ciJSON(page)
	}
	_, err = fmt.Fprintln(c.out, page.Batches[0].Message)
	return err
}

// nextFeedback calls the daemon until a batch comes or the deadline is past. A page with no batch is the end of
// the time.
func (d daemonClient) nextFeedback(ctx context.Context, ref string, in artifact.ArtifactFeedbackWait, deadline time.Time, floor time.Duration) (artifact.ArtifactFeedbackPage, error) {
	var none artifact.ArtifactFeedbackPage
	var failing time.Time
	var lastErr error
	for {
		left := time.Until(deadline).Round(time.Millisecond)
		if left <= 0 {
			break
		}
		in.Max = min(left, maxDaemonWait).String()
		began := time.Now()
		page, err := d.ArtifactFeedbackWait(ctx, ref, in)
		lastErr = nil
		switch {
		case errors.Is(err, session.ErrNoDaemon):
			// A daemon that restarts or updates does not answer for a moment. A minute with no answer is an error.
			lastErr = err
			if failing.IsZero() {
				failing = began
			}
			if time.Since(failing) >= feedbackRetryFor {
				return none, artifactErr(err)
			}
		case err != nil:
			return none, artifactErr(err)
		case len(page.Batches) > 0:
			return page, nil
		default:
			failing = time.Time{}
		}
		// A call that answers none at once must not spin.
		if gap := floor - time.Since(began); gap > 0 {
			select {
			case <-ctx.Done():
				return none, ctx.Err()
			case <-time.After(min(gap, time.Until(deadline))):
			}
		}
	}
	if lastErr != nil {
		return none, artifactErr(lastErr)
	}
	return none, nil
}

// cropWait is how long the daemon holds the crop of a comment that is still in the queue.
const cropWait = "60s"

// artifactFeedbackShow runs `oversire artifact feedback show [<batch> | --open] [--crops] [--json]`. It prints the
// message of one batch, or of each batch that has open comments. --crops also writes the PNG of each comment to the
// temp folder and prints its path. It only reads.
func (c *cli) artifactFeedbackShow(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact feedback show")
	open := f.fs.Bool("open", false, "each batch that has open comments, oldest first")
	crops := f.fs.Bool("crops", false, "write the PNG of each comment and print its path")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 || (len(pos) == 1) == *open {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page artifact.ArtifactFeedbackPage
	if *open {
		page, err = d.ArtifactFeedbackOpen(ctx)
	} else {
		page, err = d.ArtifactFeedbackShow(ctx, pos[0])
	}
	if err != nil {
		return artifactErr(err)
	}
	if *f.json {
		return c.ciJSON(page)
	}
	if len(page.Batches) == 0 {
		_, err = fmt.Fprintln(c.out, "No open feedback.")
		return err
	}
	for i, fb := range page.Batches {
		if i > 0 {
			if _, err = fmt.Fprintln(c.out); err != nil {
				return err
			}
		}
		if _, err = fmt.Fprintln(c.out, strings.TrimRight(fb.Message, "\n")); err != nil {
			return err
		}
	}
	if *crops {
		return c.cropFiles(ctx, d, page)
	}
	return nil
}

// cropFiles writes the PNG of each comment of each batch to <temp>/oversire-crops/<batch>/<comment>.png and prints
// its path. A comment with no crop prints the reason. A crop that is still in the queue says to run the command
// again. The exit code stays 0, so the agent reads the lines.
func (c *cli) cropFiles(ctx context.Context, d daemonClient, page artifact.ArtifactFeedbackPage) error {
	old := false
	for _, fb := range page.Batches {
		old = old || len(fb.Comments) == 0
		for _, id := range fb.Comments {
			raw, err := d.ArtifactCrop(ctx, id, cropWait)
			var de *daemonError
			var line string
			switch {
			case errors.As(err, &de) && de.Status == http.StatusServiceUnavailable:
				line, err = id+" crop in the queue; run the command again", nil
			case errors.As(err, &de) && de.Status == http.StatusNotFound:
				line, err = id+" no crop: "+strings.TrimPrefix(de.Msg, id+" has no crop: "), nil
			case err != nil:
				return artifactErr(err)
			default:
				var path string
				if path, err = c.cropFile(fb.Batch, id, raw); err == nil {
					line = id + " " + path
				}
			}
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(c.out, line); err != nil {
				return err
			}
		}
	}
	if old {
		// A daemon before the crops sends no ids.
		_, err := fmt.Fprintln(c.out, "No crops: update the daemon (oversire update).")
		return err
	}
	return nil
}

// cropFile writes the PNG of a comment of the batch under the temp folder and gives its path.
func (c *cli) cropFile(batch, id string, raw []byte) (string, error) {
	dir := filepath.Join(os.TempDir(), "oversire-crops", batch)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, id+".png")
	return path, os.WriteFile(path, raw, 0o600)
}
