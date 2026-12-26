package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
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

// itemPart is one command on the comments, files and links of an item, or archive, delete and restore.
type itemPart struct {
	sub, action, second string // second is the name of the argument after the key
	many, undo          bool   // many takes more than one key
	bodyFile, out       string
	show                func(json.RawMessage) error
}

// itemParts runs the commands of the comments, files and links of an item, and archive, delete and restore.
func (c *cli) itemParts(ctx context.Context, sub string, args []string) error {
	if sub == "attachment" || sub == "comment" {
		if len(args) == 0 {
			return &exitError{2, errors.New(itemUsage)}
		}
		sub, args = sub+" "+args[0], args[1:]
	}
	f := c.newAppFlags("item " + sub)
	p := &itemPart{sub: sub}
	if err := c.itemPartFlags(p, f.fs); err != nil {
		return err
	}
	pos, err := f.parse(args)
	if err != nil {
		return f.usage(itemUsage, err)
	}
	keys, err := p.keys(f, pos)
	if err != nil {
		return err
	}
	a := map[string]any{}
	if p.second != "" {
		a[p.second] = pos[len(pos)-1]
	}
	if p.undo {
		a["on"] = false
	}
	if p.bodyFile != "" {
		if a["body"], err = c.readBody(p.bodyFile); err != nil {
			return err
		}
	}
	if sub == "attachment get" {
		return c.itemDownload(ctx, f, keys[0], pos[1], p.out)
	}
	return c.itemPartEach(ctx, f, p, a, keys)
}

// itemPartFlags sets the action of p.sub and registers its flags.
func (c *cli) itemPartFlags(p *itemPart, fs *flag.FlagSet) error {
	switch p.sub {
	case "attachment ls":
		p.action, p.show, p.many = "item.attachments", c.printItemFiles, true
	case "attachment get":
		p.second = "id"
		fs.StringVar(&p.out, "out", "", "the file to write")
	case "attachment rm":
		p.action, p.second = "item.removeAttachment", "id"
	case "comments":
		p.action, p.show, p.many = "item.comments", c.printItemComments, true
	case "comment edit":
		p.action, p.second = "item.editComment", "id"
		fs.StringVar(&p.bodyFile, "body-file", "", "the Markdown comment: a file, or - for stdin")
	case "comment rm":
		p.action, p.second = "item.deleteComment", "id"
	case "links":
		p.action, p.show, p.many = "item.links", c.printItemLinks, true
	case "unlink":
		p.action, p.second = "item.removeLink", "url"
	case "archive":
		p.action, p.many = "item.archive", true
		fs.BoolVar(&p.undo, "undo", false, "bring the item back from the archive")
	case "delete", "restore":
		p.action, p.many = "item."+p.sub, true
	default:
		return &exitError{2, fmt.Errorf("unknown item command %q\n%s", p.sub, itemUsage)}
	}
	return nil
}

// keys checks the arguments and gives the normal keys.
func (p *itemPart) keys(f *appFlags, pos []string) ([]string, error) {
	keys := pos
	if p.second != "" && len(pos) > 0 {
		keys = pos[:len(pos)-1]
	}
	if len(keys) == 0 || !p.many && len(keys) != 1 || p.sub == "comment edit" && p.bodyFile == "" || p.sub == "attachment get" && p.out == "" {
		return nil, f.usage(itemUsage, nil)
	}
	project := ""
	var err error
	if *f.project != "" {
		if project, err = groom.NormalProject(*f.project); err != nil {
			return nil, f.usage(itemUsage, err)
		}
	}
	for n := range keys {
		if keys[n], err = itemKey(keys[n], project); err != nil {
			return nil, f.usage(itemUsage, err)
		}
	}
	return keys, nil
}

// itemPartEach runs the action for each key. A key that fails does not stop the others.
func (c *cli) itemPartEach(ctx context.Context, f *appFlags, p *itemPart, a map[string]any, keys []string) error {
	var failed []error
	for _, key := range keys {
		a["key"] = key
		err := c.runAction(ctx, f, p.action, a, p.show)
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
