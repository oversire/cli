package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/oversire/cli/ticket"
	"github.com/oversire/cli/wire"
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
	deadline := time.Now().Add(wait)
	var failing time.Time
	var lastErr error
	for {
		left := time.Until(deadline).Round(time.Millisecond)
		if left <= 0 {
			break
		}
		in := wire.ArtifactFeedbackWait{Session: cmp.Or(*f.session, as.id), Harness: cmp.Or(*f.harness, as.harness), Max: min(left, maxDaemonWait).String()}
		began := time.Now()
		page, err := d.ArtifactFeedbackWait(ctx, pos[0], in)
		lastErr = nil
		switch {
		case errors.Is(err, ticket.ErrNoDaemon):
			// A daemon that restarts or updates does not answer for a moment. A minute with no answer is an error.
			lastErr = err
			if failing.IsZero() {
				failing = began
			}
			if time.Since(failing) >= feedbackRetryFor {
				return artifactErr(err)
			}
		case err != nil:
			return artifactErr(err)
		case len(page.Batches) > 0:
			if *f.json {
				return c.ciJSON(page)
			}
			_, err = fmt.Fprintln(c.out, page.Batches[0].Message)
			return err
		default:
			failing = time.Time{}
		}
		// A call that answers none at once must not spin.
		if gap := waitFloor - time.Since(began); gap > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(min(gap, time.Until(deadline))):
			}
		}
	}
	if lastErr != nil {
		return artifactErr(lastErr)
	}
	if _, err := fmt.Fprintf(c.out, "No feedback on %s in %s.\n", pos[0], wait); err != nil {
		return err
	}
	return &exitError{exitFeedbackTimeout, errSilent}
}

// artifactFeedbackShow runs `oversire artifact feedback show [<batch> | --open] [--crops] [--json]`. It prints the
// message of one batch, or of each batch that has open comments. --crops also prints the crops of the comments. It
// only reads.
func (c *cli) artifactFeedbackShow(ctx context.Context, args []string) error {
	f := c.newAppFlags("artifact feedback show")
	open := f.fs.Bool("open", false, "each batch that has open comments, oldest first")
	crops := f.fs.Bool("crops", false, "print the crops of the comments too")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 || (len(pos) == 1) == *open {
		return f.usage(artifactUsage, err)
	}
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	var page wire.ArtifactFeedbackPage
	if *open {
		page, err = d.ArtifactFeedbackOpen(ctx)
	} else {
		page, err = d.ArtifactFeedbackShow(ctx, pos[0], *crops)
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
		if _, err = fmt.Fprintln(c.out, fb.Message); err != nil {
			return err
		}
	}
	if *crops {
		_, err = fmt.Fprintln(c.out, "No crops: this daemon makes no crops yet.")
	}
	return err
}
