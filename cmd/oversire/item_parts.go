package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/groom"
	"github.com/oversire/cli/internal/tracker/work"
)

// downloadTimeout is the limit of the download of one file.
const downloadTimeout = 10 * time.Minute

// itemParts runs the commands of the comments, files and links of an item, and archive, delete and restore.
func (c *cli) itemParts(ctx context.Context, sub string, args []string) error {
	if sub == "attachment" || sub == "comment" {
		if len(args) == 0 {
			return &exitError{2, errors.New(itemUsage)}
		}
		sub, args = sub+" "+args[0], args[1:]
	}
	f := c.newAppFlags("item " + sub)
	var undo bool
	var bodyFile, out string
	var action string
	var show func(json.RawMessage) error
	// many takes more than one key. second is the name of the argument after the key.
	many, second := false, ""
	switch sub {
	case "attachment ls":
		action, show, many = "item.attachments", c.printItemFiles, true
	case "attachment get":
		second = "id"
		f.fs.StringVar(&out, "out", "", "the file to write")
	case "attachment rm":
		action, second = "item.removeAttachment", "id"
	case "comments":
		action, show, many = "item.comments", c.printItemComments, true
	case "comment edit":
		action, second = "item.editComment", "id"
		f.fs.StringVar(&bodyFile, "body-file", "", "the Markdown comment: a file, or - for stdin")
	case "comment rm":
		action, second = "item.deleteComment", "id"
	case "links":
		action, show, many = "item.links", c.printItemLinks, true
	case "unlink":
		action, second = "item.removeLink", "url"
	case "archive":
		action, many = "item.archive", true
		f.fs.BoolVar(&undo, "undo", false, "bring the item back from the archive")
	case "delete", "restore":
		action, many = "item."+sub, true
	default:
		return &exitError{2, fmt.Errorf("unknown item command %q\n%s", sub, itemUsage)}
	}
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(itemUsage, err)
	}
	keys := pos
	if second != "" && len(pos) > 0 {
		keys = pos[:len(pos)-1]
	}
	if len(keys) == 0 || !many && len(keys) != 1 || sub == "comment edit" && bodyFile == "" || sub == "attachment get" && out == "" {
		return f.usage(itemUsage, nil)
	}
	project := ""
	if *f.project != "" {
		if project, err = groom.NormalProject(*f.project); err != nil {
			return f.usage(itemUsage, err)
		}
	}
	for n := range keys {
		if keys[n], err = itemKey(keys[n], project); err != nil {
			return f.usage(itemUsage, err)
		}
	}
	a := map[string]any{}
	if second != "" {
		a[second] = pos[len(pos)-1]
	}
	if undo {
		a["on"] = false
	}
	if bodyFile != "" {
		if a["body"], err = c.readBody(bodyFile); err != nil {
			return err
		}
	}
	if sub == "attachment get" {
		return c.itemDownload(ctx, f, keys[0], pos[1], out)
	}
	// A key that fails does not stop the others.
	var failed []error
	for _, key := range keys {
		a["key"] = key
		err := c.runAction(ctx, f, action, a, show)
		if exit, ok := errors.AsType[*exitError](err); ok && exit.code == 1 {
			failed = append(failed, exit.err)
		} else if err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return &exitError{1, errors.Join(failed...)}
	}
	return nil
}

// itemDownload writes a file of an item to out. A download that fails leaves out as it was.
func (c *cli) itemDownload(ctx context.Context, f *appFlags, key, id, out string) (err error) {
	d, err := c.daemonClient()
	if err != nil {
		return err
	}
	long := *d.http
	long.Timeout = downloadTimeout
	d.http = &long
	res, err := d.do(ctx, http.MethodGet, "/v1/item-files/"+url.PathEscape(id)+"?key="+url.QueryEscape(key), nil)
	if err != nil {
		return &exitError{3, session.ErrNoDaemon}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if err != nil {
			return err
		}
		return d.statusError(res, data)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(out), ".oversire-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	size, err := io.Copy(tmp, res.Body)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("the file did not load: %w", err)
	}
	if err := os.Rename(tmp.Name(), out); err != nil {
		return err
	}
	if *f.json {
		return c.printJSON(map[string]any{"file": out, "bytes": size})
	}
	fmt.Fprintf(c.out, "Wrote %s (%d bytes).\n", out, size)
	return nil
}

// keyOfAddress gives the key of a ticket from its address before a move. It gives each other text as it is.
func (c *cli) keyOfAddress(ctx context.Context, f *appFlags, address string) (string, error) {
	if !strings.Contains(address, "://") {
		return address, nil
	}
	res, err := c.callAction(ctx, f, "item.find", map[string]any{"ref": address})
	if err != nil {
		return "", err
	}
	if res.Status != app.AppCallOK {
		return "", &exitError{1, errors.New(res.Summary)}
	}
	var found struct{ Key string }
	if err := json.Unmarshal(res.Data, &found); err != nil {
		return "", fmt.Errorf("The answer is not valid: %w", err)
	}
	return found.Key, nil
}

func (c *cli) printItemFiles(data json.RawMessage) error {
	var list []work.ItemAttachment
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	for _, a := range list {
		fmt.Fprintf(c.out, "%s  %d  %s  %s\n", a.ID, a.Size, a.At, a.Name)
	}
	return nil
}

func (c *cli) printItemComments(data json.RawMessage) error {
	var list []work.ItemComment
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	for _, x := range list {
		author := x.Author
		if x.Agent != "" {
			author += " (" + x.Agent + ")"
		}
		fmt.Fprintf(c.out, "\n%s  %s  %s\n%s\n", x.ID, author, x.At, strings.TrimSpace(x.Body))
	}
	return nil
}

func (c *cli) printItemLinks(data json.RawMessage) error {
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	for _, link := range list {
		fmt.Fprintln(c.out, link)
	}
	return nil
}
