package github

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// entry is one row of the test list.
type entry struct {
	ID   int
	At   int  // minutes after t0
	Busy bool // busy for 10 minutes
}

func readEntries(body []byte, after time.Time) (Listing, error) {
	var rows []entry
	if err := json.Unmarshal(body, &rows); err != nil {
		return Listing{}, err
	}
	var l Listing
	for _, row := range rows {
		at := t0.Add(time.Duration(row.At) * time.Minute)
		if at.After(l.Newest) {
			l.Newest = at
		}
		if row.Busy {
			until := at.Add(10 * time.Minute)
			l.Busy, l.BusyUntil = true, &until
		}
		if at.After(after) {
			l.Events = append(l.Events, wire.ProviderEvent{ID: strconv.Itoa(row.ID), At: at})
		}
	}
	return l, nil
}

func TestPollList(t *testing.T) {
	type step struct {
		list     string        // "": a 304
		later    time.Duration // the clock moves before the poll
		events   []string
		baseline bool
		busy     bool
	}
	for name, tt := range map[string]struct {
		cursor provider.Cursor
		steps  []step
	}{
		"baseline, 304, change, no repeat": {steps: []step{
			{list: `[{"ID":1,"At":1}]`, baseline: true},
			{},
			{list: `[{"ID":3,"At":3},{"ID":2,"At":2},{"ID":1,"At":1}]`, events: []string{"2", "3"}},
			{list: `[{"ID":3,"At":3},{"ID":2,"At":2}]`},
			{list: `[]`},
			{list: `[{"ID":3,"At":3}]`},
		}},
		"a bad cursor":        {cursor: "not JSON", steps: []step{{list: `[{"ID":1,"At":1}]`, baseline: true}}},
		"a mark with no time": {cursor: "{}", steps: []step{{list: `[{"ID":1,"At":1}]`, events: []string{"1"}}}},
		"an empty list": {steps: []step{
			{list: `[]`, baseline: true},
			{list: `[{"ID":1,"At":1}]`, events: []string{"1"}},
		}},
		"busy until its end": {steps: []step{
			{list: `[{"ID":1,"At":0,"Busy":true}]`, baseline: true, busy: true},
			{later: 9 * time.Minute, busy: true},
			{later: 2 * time.Minute},
			{},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			c := r.client()
			cursor := tt.cursor
			etag := 0
			for i, s := range tt.steps {
				r.advance(s.later)
				if s.list == "" {
					r.answers.On("GET", "list", reply(304, "", ""))
				} else {
					etag++
					r.answers.On("GET", "list", reply(200, s.list, strconv.Quote(strconv.Itoa(etag))))
				}
				page, err := c.PollList(t.Context(), "list", cursor, readEntries)
				if err != nil {
					t.Fatal(i, err)
				}
				var ids []string
				for _, e := range page.Events {
					ids = append(ids, e.ID)
				}
				if !slices.Equal(ids, s.events) || page.Baseline != s.baseline || page.Busy != s.busy || page.Budget == nil {
					t.Fatal(i, ids, page.Baseline, page.Busy, page.Budget)
				}
				if i > 0 {
					want := strconv.Quote(strconv.Itoa(etag))
					if s.list != "" {
						want = strconv.Quote(strconv.Itoa(etag - 1))
					}
					if got := r.sent()[i].Header.Get("If-None-Match"); got != want {
						t.Fatal(i, got, want)
					}
				}
				cursor = page.Cursor
			}
		})
	}

	for name, tt := range map[string]struct {
		status int
		kind   error
	}{"a 404": {404, provider.ErrNotFound}, "a block": {429, provider.ErrRateLimited}, "a bad list": {200, nil}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.answers.On("GET", "list", reply(tt.status, `{"not":"a list"}`, ""))
			page, err := r.client().PollList(t.Context(), "list", "", readEntries)
			if err == nil || tt.kind != nil && !errors.Is(err, tt.kind) || page.Cursor != "" || page.Baseline || page.Budget != nil {
				t.Fatal(page, err)
			}
		})
	}
}

func TestAccountRepo(t *testing.T) {
	for value, want := range map[string]string{
		" o/my.repo-1 ": "o/my.repo-1",
		"":              "",
		"a/b,c/d":       "",
		"repo":          "",
		"a/b/c":         "",
		"a b/c":         "",
	} {
		got, err := AccountRepo(provider.Account{Values: map[string]string{"repos": value}})
		if got != want || (want == "") != (provider.Code(err) == "repos" && errors.Is(err, provider.ErrVendor)) {
			t.Error(value, got, err)
		}
	}
}
