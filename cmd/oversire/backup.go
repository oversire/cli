package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/backup"
	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/settings"
)

const backupUsage = `  oversire backup now|ls|status [--json]                copy the tickets to the home's backup folder, list or show the state
  oversire backup check [NAME] [--json]
  oversire backup folder [PATH] [--json]                show or set the backup folder of the home
  oversire backup restore NAME [--json]                 put a copy back; the daemon of this machine must be off
`

const backupHelp = `The daemon of the home makes a copy each day and checks it. It keeps the copies of the last days
(settings: backup.keepDays) and one copy for each of the last 8 weeks.
PATH is a full path on the home. Use a disk that is not the disk of the data. "" stops the backup.
Without NAME, check takes the newest copy.
restore acts on this machine. Stop the daemon first. The database from before stays next to the new one.
Only a person runs folder PATH and restore. An agent cannot run them.
Exit codes: 0 ok, 1 failed or not allowed, 2 usage, 3 no daemon or the daemon is not ready.`

// backup runs `oversire backup now|ls|status|check|folder|restore`.
func (c *cli) backup(ctx context.Context, args []string) error {
	usage := backupUsage + "\n" + backupHelp
	sub := ""
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	f := c.newAppFlags("backup " + sub)
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(usage, err)
	}
	switch len(pos) {
	case 0:
		return c.backupPlain(ctx, f, sub, usage)
	case 1:
		return c.backupWith(ctx, f, sub, pos[0], usage)
	}
	return f.usage(usage, nil)
}

// backupPlain runs a backup command that has no word.
func (c *cli) backupPlain(ctx context.Context, f *appFlags, sub, usage string) error {
	switch sub {
	case "now":
		return c.runAction(ctx, f, "backup.now", map[string]any{}, nil)
	case "ls":
		return c.runAction(ctx, f, "backup.ls", map[string]any{}, c.printBackups)
	case "status":
		return c.runAction(ctx, f, "backup.status", map[string]any{}, nil)
	case "check":
		return c.runAction(ctx, f, "backup.check", map[string]any{}, nil)
	case "folder":
		return c.backupFolder(ctx, f)
	}
	return f.usage(usage, nil)
}

// backupWith runs a backup command that has one word.
func (c *cli) backupWith(ctx context.Context, f *appFlags, sub, word, usage string) error {
	switch sub {
	case "check":
		return c.runAction(ctx, f, "backup.check", map[string]any{"name": word}, nil)
	case "folder":
		values := map[string]any{"folder": word}
		return c.runAction(ctx, f, "settings.set", map[string]any{"section": settings.Backup, "values": values}, nil)
	case "restore":
		return c.backupRestore(ctx, f, word)
	}
	return f.usage(usage, nil)
}

func (c *cli) backupFolder(ctx context.Context, f *appFlags) error {
	res, err := c.callAction(ctx, f, "settings.show", map[string]any{"section": settings.Backup})
	if err != nil {
		return err
	}
	if *f.json || res.Status != app.AppCallOK {
		return c.showAction(f, res, nil)
	}
	var out struct {
		Sections map[settings.Section]struct {
			Value settings.BackupSettings `json:"value"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil {
		return err
	}
	folder := out.Sections[settings.Backup].Value.Folder
	if folder == "" {
		folder = "No backup folder is set. Set one: oversire backup folder PATH"
	}
	fmt.Fprintln(c.out, folder)
	return nil
}

func (c *cli) printBackups(data json.RawMessage) error {
	var list []backup.Report
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tMADE\tITEMS\tFILES\tMB\tVERSION\tPROBLEM")
	for _, r := range list {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%s\t%s\n", r.Name, r.At.Local().Format(time.DateTime), r.Counts["items"], r.Files,
			(r.Bytes+1<<20-1)>>20, r.Version, r.Problem)
	}
	return w.Flush()
}

// backupRestore puts a copy back into the data folder of this machine. It uses no daemon.
func (c *cli) backupRestore(ctx context.Context, f *appFlags, name string) error {
	if f.agent() != "" {
		return &exitError{1, errors.New("An agent cannot run oversire backup restore. Ask the user to run it.")}
	}
	if _, paired, err := c.loadClientLink(); err != nil {
		return err
	} else if paired && c.clientOn() {
		return &exitError{1, errors.New("This CLI is a client of another machine. Run oversire backup restore on the home.")}
	}
	cfg, _, err := c.paths.LoadConfig()
	if err != nil {
		return err
	}
	data, err := cfg.Data()
	if err != nil {
		return err
	}
	book, err := settings.Open(settings.Options{Path: c.paths.Settings(), Log: c.log})
	if err != nil {
		return err
	}
	r, err := openBackup(data, cfg.Machine(), nil, nil, book.Now, c.log).Restore(ctx, name, data)
	if err != nil {
		return &exitError{1, err}
	}
	if *f.json {
		return json.NewEncoder(c.out).Encode(r)
	}
	fmt.Fprintf(c.out, "Restored %s\n", backupText(r))
	if r.Aside != "" {
		fmt.Fprintf(c.out, "The database from before is at %s\n", r.Aside)
	}
	fmt.Fprintln(c.out, "Start the daemon: oversire daemon install")
	return nil
}
