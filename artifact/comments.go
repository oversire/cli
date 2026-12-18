package artifact

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
)

// Comments is the comments capability of the This Mac host. It keeps the comments of each
// artifact in one JSON file. onAdd gets the id of the artifact and the new count after each add.
type Comments struct {
	mu      sync.Mutex
	path    string
	onAdd   func(id string, count int)
	now     func() time.Time
	threads map[string][]artifacts.Comment
}

// NewComments makes the comments of the file at path. A missing file is empty. It makes the
// folder of the file.
func NewComments(path string, onAdd func(id string, count int)) *Comments {
	c := &Comments{path: path, onAdd: onAdd, now: time.Now, threads: map[string][]artifacts.Comment{}}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &c.threads); err != nil {
			c.threads = map[string][]artifacts.Comment{}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		c.threads = map[string][]artifacts.Comment{}
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	return c
}

// List gives the comments of version n of the artifact id. n 0 is each version. A draft has
// no comments: they go on a saved version only.
func (c *Comments) List(_ context.Context, id string, n int, args artifacts.CommentsListArgs) ([]artifacts.Comment, error) {
	if _, ok := draftID(id); ok {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []artifacts.Comment
	for _, com := range c.threads[id] {
		if n != 0 && com.Version != n {
			continue
		}
		if args.State != "" && com.State != args.State {
			continue
		}
		out = append(out, com)
	}
	return out, nil
}

// Add keeps one comment of version n of the artifact id. A draft refuses it: a comment goes on
// a saved version only.
func (c *Comments) Add(_ context.Context, id string, n int, args artifacts.CommentsAddArgs) (artifacts.Comment, error) {
	if _, ok := draftID(id); ok {
		return artifacts.Comment{}, artifacts.ErrForbidden
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now().UTC()
	com := artifacts.Comment{
		ID:         "c" + now.Format("20060102T150405.000000000") + "-" + randomSuffix(),
		ArtifactID: id,
		Version:    n,
		Anchor:     args.Anchor,
		Text:       args.Text,
		AuthorKind: artifacts.AuthorUser,
		State:      artifacts.CommentOpen,
		Revision:   1,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	c.threads[id] = append(c.threads[id], com)
	if err := c.save(); err != nil {
		return artifacts.Comment{}, err
	}
	if c.onAdd != nil {
		c.onAdd(id, len(c.threads[id]))
	}
	return com, nil
}

// Count gives the number of comments of the artifact id.
func (c *Comments) Count(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.threads[id])
}

func (c *Comments) save() error {
	raw, err := json.MarshalIndent(c.threads, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".comments-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, c.path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func randomSuffix() string {
	b := make([]byte, 4)
	if _, err := randRead(b); err != nil {
		return "00000000"
	}
	return hexEncode(b)
}
