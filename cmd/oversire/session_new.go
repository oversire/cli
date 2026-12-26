package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"

	"github.com/oversire/cli/internal/session"
)

// sessionOptions prints what a new session can have. It runs the action session.options.
func (c *cli) sessionOptions(ctx context.Context, args []string) error {
	f := c.newAppFlags("session options")
	if pos, err := f.parse(args); err != nil || len(pos) != 0 {
		return sessionUsageErr(err)
	}
	return c.runAction(ctx, f, "session.options", map[string]any{}, c.printData)
}

// sessionNew starts a session with no item. It uploads the files to the daemon, then runs the action session.new.
func (c *cli) sessionNew(ctx context.Context, args []string) error {
	f := c.newAppFlags("session new")
	title := f.fs.String("title", "", "the title of the intake item; the default is the first line of the prompt")
	agent := f.fs.String("agent", "", "the agent; the default is the agent of the project")
	machine := f.fs.String("machine", "", "the machine of the group; the default is the sessions machine")
	intake := f.fs.Bool("intake", false, "make an intake item first")
	var files stringList
	f.fs.Var(&files, "file", "a file for the agent; give it again for more files")
	pos, err := f.parse(args)
	if err != nil || len(pos) > 1 {
		return sessionUsageErr(err)
	}
	project, err := f.projectArg()
	if err != nil {
		return sessionUsageErr(err)
	}
	a := map[string]any{"project": project, "title": *title, "agent": *agent, "machine": *machine, "intake": *intake}
	if len(pos) == 1 {
		a["prompt"] = pos[0]
	}
	if len(files) > 0 {
		var body session.WorkspaceFiles
		for _, p := range files {
			data, err := os.ReadFile(p)
			if err != nil {
				return &exitError{1, err}
			}
			body.Files = append(body.Files, session.WorkspaceFile{Name: filepath.Base(p), Data: data})
		}
		d, err := c.sessionClient()
		if err != nil {
			return err
		}
		var res session.WorkspaceFilesResult
		if err := d.call(ctx, http.MethodPost, "/v1/files", body, &res); err != nil {
			return err
		}
		a["files"] = res.Paths
	}
	return c.runAction(ctx, f, "session.new", a, nil)
}
