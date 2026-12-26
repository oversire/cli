// Package signedfile reads a file at an address that holds its own signature. It sends no token.
package signedfile

import (
	"context"
	"io"
	"net/http"
	"time"
)

// Reader reads signed addresses.
type Reader struct{ client *http.Client }

// New gives a reader whose limit is that of a large file. A caller can set a shorter one.
func New() *Reader { return &Reader{&http.Client{Timeout: 10 * time.Minute}} }

// Open gives the body of a 200 answer. A different answer gives no body and its status line.
func (r *Reader) Open(ctx context.Context, address string) (body io.ReadCloser, status string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, "", err
	}
	res, err := r.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, res.Status, nil
	}
	return res.Body, "", nil
}
