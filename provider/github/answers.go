package github

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	maxFiles     = 1000
	maxBytes     = 16 << 20
	maxBodyBytes = 2 << 20 // after gzip
	maxAge       = 14 * 24 * time.Hour
	cleanEvery   = time.Hour
	cleanedFile  = "cleaned" // its time is the time of the last clean, for all clients
)

// answers keeps the last body of each path on disk. They hold private names and titles, and no token.
// A failed read or write is a miss.
type answers struct {
	dir string // "": keep nothing
	now func() time.Time
}

type keptAnswer struct {
	V    int    `json:"v"`
	Key  string `json:"key"`
	ETag string `json:"etag"`
	Body []byte `json:"body"` // gzip
}

func (a answers) file(path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(a.dir, hex.EncodeToString(sum[:16])+".json")
}

func (a answers) get(path string) (etag string, body []byte, ok bool) {
	if a.dir == "" {
		return "", nil, false
	}
	file := a.file(path)
	data, err := os.ReadFile(file)
	if err != nil {
		return "", nil, false
	}
	var k keptAnswer
	if json.Unmarshal(data, &k) == nil && k.V == 1 && k.Key == path {
		if z, err := gzip.NewReader(bytes.NewReader(k.Body)); err == nil {
			if body, err = io.ReadAll(z); err == nil {
				a.touch(file) // the time of the last use
				return k.ETag, body, true
			}
		}
	}
	_ = os.Remove(file)
	return "", nil, false
}

func (a answers) put(path, etag string, body []byte) {
	if a.dir == "" {
		return
	}
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	_, err := z.Write(body)
	if cmp.Or(err, z.Close()) != nil || packed.Len() > maxBodyBytes {
		return
	}
	data, err := json.Marshal(keptAnswer{V: 1, Key: path, ETag: etag, Body: packed.Bytes()})
	if err != nil || os.MkdirAll(a.dir, 0o700) != nil {
		return
	}
	// Many clients use the folder, so no reader must see a part of a file.
	tmp, err := os.CreateTemp(a.dir, "*.tmp") // mode 0600
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if cmp.Or(err, tmp.Close()) != nil {
		return
	}
	file := a.file(path)
	if os.Rename(tmp.Name(), file) == nil {
		a.touch(file)
		a.clean()
	}
}

func (a answers) touch(file string) {
	now := a.now()
	_ = os.Chtimes(file, now, now)
}

// clean removes the files over a limit, the oldest use first.
func (a answers) clean() {
	marker := filepath.Join(a.dir, cleanedFile)
	if info, err := os.Stat(marker); err == nil && a.now().Sub(info.ModTime()) < cleanEvery {
		return
	}
	if os.WriteFile(marker, nil, 0o600) != nil {
		return
	}
	a.touch(marker)
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		return
	}
	var files []os.FileInfo
	for _, e := range entries {
		if info, err := e.Info(); err == nil && e.Name() != cleanedFile {
			files = append(files, info)
		}
	}
	slices.SortFunc(files, func(x, y os.FileInfo) int { return y.ModTime().Compare(x.ModTime()) })
	var total int64
	for i, f := range files {
		total += f.Size()
		if i >= maxFiles || total > maxBytes || a.now().Sub(f.ModTime()) > maxAge {
			_ = os.Remove(filepath.Join(a.dir, f.Name()))
		}
	}
}
