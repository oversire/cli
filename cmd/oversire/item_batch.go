package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/oversire/cli/internal/core/app"
)

const (
	maxUploadBytes = 100 << 20
	uploadTimeout  = 330 * time.Second
	// oldHome: a home with no batch support ignores the new args and has no route for file bytes.
	oldHome = "Update oversire on the home."
)

// batchCall is one call of item.batch.
type batchCall struct {
	As     string         `json:"as,omitempty"`
	Action string         `json:"action"`
	Args   map[string]any `json:"args,omitempty"`
}

// batchData is the data of the answer of item.batch.
type batchData struct {
	Atomic, More, Replayed bool
	Results                []struct{ As, Action, Status, Key, Epic, Error, Note string }
}

// batchFile is the file of item.batch.
type batchFile struct {
	ID    string      `json:"id"`
	Calls []batchCall `json:"calls"`
}

// itemBatch runs the calls of a file: a list, or {"id", "calls"}. First it reads the texts and uploads the files that
// the args name. A path is next to the file.
func (c *cli) itemBatch(ctx context.Context, f *appFlags, path, id string, dryRun bool) error {
	file, err := c.itemBatchRead(path)
	if err != nil {
		return err
	}
	if err := c.itemBatchLoad(ctx, path, file.Calls); err != nil {
		return err
	}
	if id = cmp.Or(id, file.ID); id == "" {
		// The same command of the same session has the same id, so a second send after a time limit changes nothing.
		b, err := json.Marshal(file.Calls)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(append([]byte(f.agent()+"\n"), b...))
		id = "cli-" + hex.EncodeToString(sum[:16])
	}
	d, err := c.sendBatch(ctx, f, id, file.Calls, dryRun)
	if err == nil || d.Atomic || dryRun || *f.json {
		return err
	}
	var done []string
	for i, r := range d.Results {
		if r.Status == "ok" {
			done = append(done, fmt.Sprint(i+1))
		}
	}
	if len(done) > 0 {
		fmt.Fprintf(c.out, "These calls are done: %s. Remove them from the file before you change it.\n", strings.Join(done, ", "))
	}
	return err
}

// itemBatchRead reads the file of item.batch from a path, or from stdin for -.
func (c *cli) itemBatchRead(path string) (batchFile, error) {
	var file batchFile
	text, err := c.readBody(path)
	if err != nil {
		return file, err
	}
	var into any = &file
	if strings.HasPrefix(strings.TrimSpace(text), "[") {
		into = &file.Calls
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return file, &exitError{2, fmt.Errorf("the file is not a list of calls: %w", err)}
	}
	return file, nil
}

// itemBatchLoad puts the texts and the uploaded files that the args name into the calls.
func (c *cli) itemBatchLoad(ctx context.Context, path string, calls []batchCall) error {
	dir := filepath.Dir(path)
	if path == "-" {
		var err error
		if dir, err = c.workdir(); err != nil {
			return err
		}
	}
	beside := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	for _, call := range calls {
		if p, ok := call.Args["bodyFile"].(string); ok {
			body, err := c.readBody(beside(p))
			call.Args["body"] = body
			if err != nil {
				return err
			}
			delete(call.Args, "bodyFile")
		}
		files, _ := call.Args["files"].([]any)
		for i, v := range files {
			if p, ok := v.(string); ok {
				var err error
				if files[i], err = c.uploadFile(ctx, beside(p), filepath.Base(p)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// sendBatch sends the calls as one item.batch, again while the daemon has more, and prints what each call did.
func (c *cli) sendBatch(ctx context.Context, f *appFlags, id string, calls []batchCall, dryRun bool) (batchData, error) {
	res, d, err := c.itemBatchPost(ctx, f, map[string]any{"id": id, "calls": calls, "dryRun": dryRun})
	if err != nil {
		return d, err
	}
	if *f.json {
		return d, c.showAction(f, res, nil)
	}
	if err := c.itemBatchPrint(res, d, calls); err != nil {
		return d, err
	}
	if res.Status != app.AppCallOK {
		return d, &exitError{1, errors.New(res.Summary)}
	}
	return d, nil
}

// itemBatchPost calls item.batch until the daemon has no more. After an error, d is the data of the last good answer.
func (c *cli) itemBatchPost(ctx context.Context, f *appFlags, args map[string]any) (res app.AppCallResult, d batchData, err error) {
	for {
		if res, err = c.callAction(ctx, f, "item.batch", args); err != nil {
			return res, d, err
		}
		d = batchData{}
		if len(res.Data) > 0 {
			if err := json.Unmarshal(res.Data, &d); err != nil {
				return res, d, fmt.Errorf("The answer is not valid: %w", err)
			}
		}
		if !d.More {
			return res, d, nil
		}
	}
}

// itemBatchPrint prints the summary and one row for each call.
func (c *cli) itemBatchPrint(res app.AppCallResult, d batchData, calls []batchCall) error {
	if d.Replayed {
		fmt.Fprintln(c.out, "This batch was made before. Nothing changed.")
	} else if res.Status == app.AppCallOK {
		fmt.Fprintln(c.out, res.Summary)
	}
	if len(d.Results) == 0 {
		return nil
	}
	tw := tabwriter.NewWriter(c.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "N\tCALL\tSTATUS\tKEY\tNOTE")
	for i, r := range d.Results {
		key := r.Key
		if key == "" {
			key = r.Epic
		}
		if key == "" && i < len(calls) {
			key, _ = calls[i].Args["key"].(string)
		}
		note := cmp.Or(r.Error, r.Note)
		if r.As != "" {
			note = strings.TrimSuffix(r.As+": "+note, ": ")
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", i+1, r.Action, r.Status, key, strings.ReplaceAll(note, "\n", " "))
	}
	return tw.Flush()
}

// showMany prints many items.
func (c *cli) showMany(ctx context.Context, f *appFlags, keys []string, full bool) error {
	id := "item.markdown"
	if *f.json || full {
		id = "item.get"
	}
	a := map[string]any{}
	if full {
		a["full"] = true
	}
	items, missing, err := c.itemReadMany(ctx, f, id, a, keys)
	if err != nil {
		return err
	}
	if id == "item.get" {
		b, err := json.Marshal(map[string]any{"items": items, "missing": missing})
		if err == nil {
			err = c.printData(b)
		}
		if err != nil {
			return err
		}
	} else {
		for _, item := range items {
			if err := c.printMarkdown(item); err != nil {
				return err
			}
		}
	}
	if len(missing) > 0 {
		return &exitError{1, fmt.Errorf("OverSire has no loaded item %s.", strings.Join(missing, ", "))}
	}
	return nil
}

// itemReadMany reads the items of keys. It reads again for the keys that one answer cannot hold.
func (c *cli) itemReadMany(ctx context.Context, f *appFlags, id string, a map[string]any, keys []string) ([]json.RawMessage, []string, error) {
	items, missing := []json.RawMessage{}, []string{}
	for len(keys) > 0 {
		a["keys"] = keys
		res, err := c.callAction(ctx, f, id, a)
		if err != nil {
			return nil, nil, err
		}
		var d struct {
			Items         []json.RawMessage
			Missing, More []string
		}
		switch {
		case res.Status != app.AppCallOK && strings.HasPrefix(res.Summary, "Give the key"):
			return nil, nil, &exitError{1, errors.New(oldHome)}
		case res.Status != app.AppCallOK:
			return nil, nil, &exitError{1, errors.New(res.Summary)}
		case json.Unmarshal(res.Data, &d) != nil || d.Items == nil:
			return nil, nil, &exitError{1, errors.New(oldHome)}
		}
		items, missing, keys = append(items, d.Items...), append(missing, d.Missing...), d.More
	}
	return items, missing, nil
}

// uploadFile streams a file to the home and gives its entry for the files of item.attach.
func (c *cli) uploadFile(ctx context.Context, path, name string) (map[string]any, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, &exitError{2, err}
	}
	defer file.Close()
	st, err := file.Stat()
	switch {
	case err != nil:
		return nil, &exitError{2, err}
	case st.IsDir():
		return nil, &exitError{2, fmt.Errorf("%s is a folder", path)}
	case st.Size() > maxUploadBytes:
		return nil, &exitError{2, tooLarge(st.Size(), maxUploadBytes)}
	}
	head := make([]byte, 512)
	n, err := file.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, &exitError{2, err}
	}
	bytes := io.NewSectionReader(file, 0, st.Size())
	h := sha256.New()
	if _, err := io.Copy(h, bytes); err != nil {
		return nil, &exitError{2, err}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	d, err := c.daemonClient()
	if err != nil {
		return nil, err
	}
	d.stream, d.http = bytes, &http.Client{Timeout: uploadTimeout}
	_, err = d.raw(ctx, http.MethodPut, "/v1/item-files/"+sum, "application/octet-stream", nil)
	if de, ok := errors.AsType[*daemonError](err); ok {
		switch {
		// The guard of an old daemon refuses the content type before it looks for the route.
		case de.Plain && de.Status == http.StatusNotFound, strings.Contains(de.Msg, "content type must be"):
			return nil, &exitError{3, errors.New(oldHome)}
		case de.Status == 0, de.Status == http.StatusServiceUnavailable, de.Status == http.StatusBadGateway:
			return nil, &exitError{3, err}
		}
		return nil, &exitError{1, fmt.Errorf("%s: %w", name, err)}
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"name": name, "mimeType": mediaType(name, head[:n]), "sha256": sum}, nil
}
