package oversire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/oversire/cli/internal/tracker"
	"github.com/oversire/cli/wire"
)

const (
	// freezeFor is the longest time that the old home refuses writes for a copy.
	freezeFor = 10 * time.Minute
	dialLimit = 5 * time.Second
)

// Home moves the tickets to a new home. It is a required taker (group.RequiredTaker): the tickets have no other copy.
type Home struct {
	s      *tracker.Store
	client *http.Client
}

func NewHome(s *tracker.Store) *Home {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: dialLimit}).DialContext
	return &Home{s: s, client: &http.Client{Transport: transport}}
}

// Routes gives the routes of the old home by pattern. Only a daemon of the group can call them.
func (h *Home) Routes() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"GET /v1/tickets/export":      h.export,
		"GET /v1/tickets/files/{sha}": h.file,
	}
}

// export stops the writes and sends the rows.
func (h *Home) export(w http.ResponseWriter, r *http.Request) {
	if err := h.s.Freeze(r.Context(), freezeFor); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	// The status is sent. A cut answer has no line of counts, so the new home refuses it.
	if _, err := h.s.Export(r.Context(), w); err != nil {
		h.s.Thaw()
	}
}

func (h *Home) file(w http.ResponseWriter, r *http.Request) {
	f, err := h.s.OpenBytes(r.PathValue("sha"))
	switch {
	case errors.Is(err, tracker.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = io.Copy(w, f) // the new home compares the hash
}

// TakeHome copies the tickets and the files of the old home at base. offline tells that the old home does not answer.
func (h *Home) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	resp, err := h.get(ctx, base+"/v1/tickets/export", token)
	if err != nil {
		return 0, true, nil //nolint:nilerr // the caller decides what a silent old home means
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound: // an old daemon has no tickets
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("tickets: the old home answered %s", resp.Status)
	}
	counts, err := h.s.Import(ctx, resp.Body)
	if err != nil {
		return 0, false, err
	}
	for table, n := range counts {
		if table != "people" {
			records += n
		}
	}
	hashes, err := h.s.Hashes(ctx)
	if err != nil {
		return 0, false, err
	}
	for _, sha := range hashes {
		if err := h.take(ctx, base, token, sha); err != nil {
			return 0, false, fmt.Errorf("tickets: copy the file %s: %w", sha, err)
		}
	}
	return records, false, nil
}

// take copies one file that this machine does not have. A file that the old home lost stays lost.
func (h *Home) take(ctx context.Context, base, token, sha string) error {
	if _, err := os.Stat(h.s.Path(sha)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	resp, err := h.get(ctx, base+"/v1/tickets/files/"+sha, token)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil
	default:
		return fmt.Errorf("the old home answered %s", resp.Status)
	}
	got, _, err := h.s.PutBytes(ctx, resp.Body)
	if err == nil && got != sha {
		err = errors.New("the bytes have another hash")
	}
	return err
}

func (h *Home) get(ctx context.Context, url, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return h.client.Do(req)
}

// Feature gives the daemon feature that a new home needs for the tickets here, or "" when there is no item.
func (h *Home) Feature(ctx context.Context) (string, error) {
	has, err := h.s.HasItems(ctx)
	if err != nil || !has {
		return "", err
	}
	return wire.FeatureTickets, nil
}

// Release ends the stop of the writes after a move that failed.
func (h *Home) Release() { h.s.Thaw() }
