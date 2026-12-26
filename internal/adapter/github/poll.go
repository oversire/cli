package github

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/vendors"
)

// Mark is the poll state of one list.
type Mark struct {
	ETag      string     `json:"etag,omitempty"`
	At        time.Time  `json:"at,omitzero"`
	Busy      bool       `json:"busy,omitempty"`
	BusyUntil *time.Time `json:"busyUntil,omitempty"` // nil: Busy has no end
}

// IsBusy gives Busy, until BusyUntil when it is set.
func (m Mark) IsBusy(now time.Time) bool {
	return m.Busy && (m.BusyUntil == nil || now.Before(*m.BusyUntil))
}

// Listing is what an adapter reads from a changed list.
type Listing struct {
	Events    []vendors.ProviderEvent
	Newest    time.Time
	Busy      bool
	BusyUntil *time.Time
}

// PollList makes one conditional call for the list of one repository. The cursor is one Mark.
// read maps a changed list to the events after a time.
func (c *Client) PollList(ctx context.Context, path string, since vendors.Cursor,
	read func(body []byte, after time.Time) (Listing, error),
) (vendors.EventPage, error) {
	var mark Mark
	baseline := json.Unmarshal([]byte(since), &mark) != nil
	if baseline {
		mark = Mark{}
	}
	var body json.RawMessage
	answer, err := c.GetIf(ctx, path, mark.ETag, &body)
	if err != nil {
		return vendors.EventPage{}, err
	}
	now := c.env.Now()
	page := vendors.EventPage{Budget: answer.Budget, Baseline: baseline}
	if answer.Status == http.StatusNotModified {
		if mark.BusyUntil != nil && !mark.IsBusy(now) {
			mark.Busy, mark.BusyUntil = false, nil
		}
	} else {
		listing, err := read(body, mark.At)
		if err != nil {
			return vendors.EventPage{}, err
		}
		if !baseline {
			page.Events = listing.Events
			slices.SortStableFunc(page.Events, func(x, y vendors.ProviderEvent) int { return x.At.Compare(y.At) })
		}
		at := mark.At
		if listing.Newest.After(at) {
			at = listing.Newest
		}
		if at.IsZero() {
			at = time.Unix(0, 0).UTC() // an empty list: the first entry after this gives an event
		}
		mark = Mark{ETag: answer.ETag, At: at, Busy: listing.Busy, BusyUntil: listing.BusyUntil}
	}
	cursor, err := json.Marshal(mark)
	if err != nil {
		return vendors.EventPage{}, err
	}
	page.Cursor, page.Busy = vendors.Cursor(cursor), mark.IsBusy(now)
	return page, nil
}

var repoName = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)

// AccountRepo gives the one repository of an account.
func AccountRepo(a vendors.Account) (string, error) {
	repo := strings.TrimSpace(a.Values["repos"])
	if !repoName.MatchString(repo) {
		return "", vendors.Vendor("repos", "Give one repository as owner/name.")
	}
	return repo, nil
}
