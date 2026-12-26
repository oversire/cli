package projecticon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/oversire/cli/wire"
)

// maxTaken is the most that one read of the old home gives.
const maxTaken = 2 << 20

// TakeHome copies the pictures of the user from the old home at base (group.HomeTaker).
func (b *Book) TakeHome(ctx context.Context, base, token string) (records int, offline bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	get := func(path string) ([]byte, int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(res.Body, maxTaken))
		return raw, res.StatusCode, err
	}
	raw, status, err := get("/v1/project-looks")
	switch {
	case err != nil:
		return 0, true, nil
	case status == http.StatusNotFound:
		return 0, false, nil // an old home has no pictures
	case status != http.StatusOK:
		return 0, false, fmt.Errorf("The read of the project icons answered %d.", status)
	}
	var looks map[string]wire.ProjectLook
	if err := json.Unmarshal(raw, &looks); err != nil {
		return 0, false, err
	}
	for key := range looks {
		if !keyRE.MatchString(key) { // an upload can exist also when the project shows another mark
			continue
		}
		img, status, err := get("/v1/projects/" + url.PathEscape(key) + "/icon?source=upload")
		if err != nil {
			return records, true, nil
		}
		if status != http.StatusOK {
			continue
		}
		if err := b.Upload(key, img); err != nil {
			return records, false, err
		}
		records++
	}
	return records, false, nil
}
