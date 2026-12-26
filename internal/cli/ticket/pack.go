package ticket

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// MaxAttachment is the upload limit of a Plane attachment.
const MaxAttachment = 5 << 20

// margin covers the bytes that the gzip writer keeps before it writes them out.
const margin = 512 << 10

// Packer writes a JSONL transcript as gzip files of at most Max bytes each.
// It cuts only at line ends, so each part is valid JSONL. A single line longer than Max stays whole.
type Packer struct{ Max int64 }

type counter struct {
	w io.Writer
	n int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type part struct {
	f   *os.File
	c   *counter
	z   *gzip.Writer
	any bool
}

func (p *part) close() error {
	if err := p.z.Close(); err != nil {
		p.f.Close()
		return err
	}
	return p.f.Close()
}

// Pack writes the file src into dir and gives the paths: <name>.jsonl.gz, or <name>.partN.jsonl.gz when it needs more parts.
func (p Packer) Pack(src, dir, name string) ([]string, error) {
	in, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return p.PackFrom(in, dir, name)
}

// PackFrom packs the JSONL lines of r as Pack does.
func (p Packer) PackFrom(r io.Reader, dir, name string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmps, err := p.writeParts(r, dir, name)
	var out []string
	if err == nil {
		out, err = renameParts(tmps, dir, name)
	}
	if err != nil {
		for _, t := range tmps {
			os.Remove(t)
		}
		return nil, err
	}
	return out, nil
}

// writeParts writes the lines of r to temporary gzip files in dir. It gives each file that it made, also on an error.
func (p Packer) writeParts(r io.Reader, dir, name string) (tmps []string, err error) {
	limit := max(p.Max-margin, p.Max/2)
	open := func() (*part, error) {
		f, err := os.CreateTemp(dir, name+".*.tmp")
		if err != nil {
			return nil, err
		}
		tmps = append(tmps, f.Name())
		c := &counter{w: f}
		return &part{f: f, c: c, z: gzip.NewWriter(c)}, nil
	}
	cur, err := open()
	if err != nil {
		return tmps, err
	}
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			if cur.any && cur.c.n >= limit {
				if err := cur.close(); err != nil {
					return tmps, err
				}
				if cur, err = open(); err != nil {
					return tmps, err
				}
			}
			if _, err := cur.z.Write(line); err != nil {
				return tmps, err
			}
			cur.any = true
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return tmps, rerr
		}
	}
	return tmps, cur.close()
}

// renameParts gives the temporary files their final names.
func renameParts(tmps []string, dir, name string) ([]string, error) {
	out := make([]string, len(tmps))
	for i, t := range tmps {
		out[i] = filepath.Join(dir, name+".jsonl.gz")
		if len(tmps) > 1 {
			out[i] = filepath.Join(dir, fmt.Sprintf("%s.part%d.jsonl.gz", name, i+1))
		}
		if err := os.Rename(t, out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}
