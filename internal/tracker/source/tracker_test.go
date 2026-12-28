package source_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
)

func TestStatusCategory(t *testing.T) {
	for _, c := range []struct {
		group, name string
		want        source.StatusCategory
	}{
		{"backlog", "Blocked", source.StatusTodo},
		{"unstarted", "In review", source.StatusTodo},
		{"started", "Blocked", source.StatusBlocked},
		{"started", "In Review", source.StatusReview},
		{"started", "Done soon", source.StatusProgress},
		{"completed", "Blocked", source.StatusDone},
		{"cancelled", "Dropped", source.StatusDone},
		{"", "Shipped", source.StatusDone},
		{"", "Closed", source.StatusDone},
		{"", "Blocked", source.StatusBlocked},
		{"", "Review", source.StatusReview},
		{"", "Doing", source.StatusProgress},
		{"", "In Progress", source.StatusProgress},
		{"", "Idea", source.StatusTodo},
	} {
		if got := (source.StatusOption{Group: c.group, Name: c.name}).Category(); got != c.want {
			t.Errorf("%q %q: %s", c.group, c.name, got)
		}
	}
}

func TestNewActivityEntry(t *testing.T) {
	e := source.NewActivityEntry("acme/4", "1", source.ItemChange{Kind: "added"}, "", "", time.Unix(10, 0))
	if e.ID != "acme/4|1|Added|10" || e.Text != "Added" || !e.Unread {
		t.Errorf("%+v", e)
	}
}

func TestItemChange(t *testing.T) {
	last := &source.Comment{ID: "c", Author: "grace", CreatedAt: time.Unix(0, 0).UTC()}
	comment := `{"id":"c","author":"grace","createdAt":"1970-01-01T00:00:00Z","url":""}`
	for _, c := range []struct {
		change     source.ItemChange
		json, text string
	}{
		{source.ItemChange{Kind: "added"}, `{"added":{}}`, "Added"},
		{source.ItemChange{Kind: "removed"}, `{"removed":{}}`, "Removed"},
		{source.ItemChange{Kind: "closed"}, `{"closed":{}}`, "Closed"},
		{source.ItemChange{Kind: "reopened"}, `{"reopened":{}}`, "Reopened"},
		{source.ItemChange{Kind: "mention"}, `{"mention":{}}`, "Mentioned you"},
		{source.ItemChange{Kind: "status", From: "Todo", To: "Done"}, `{"status":{"from":"Todo","to":"Done"}}`, "Status: Todo → Done"},
		{source.ItemChange{Kind: "status", From: "Done", To: "Done"}, `{"status":{"from":"Done","to":"Done"}}`, "Status: Done (set again)"},
		{source.ItemChange{Kind: "field", Name: "Title", To: "x"}, `{"field":{"name":"Title","to":"x"}}`, "Title: none → x"},
		{source.ItemChange{Kind: "assigned", User: "ann"}, `{"assigned":{"_0":"ann"}}`, "Assigned ann"},
		{source.ItemChange{Kind: "unassigned", User: "ann"}, `{"unassigned":{"_0":"ann"}}`, "Unassigned ann"},
		{source.ItemChange{Kind: "comments", New: 1, Last: last}, `{"comments":{"new":1,"last":` + comment + `}}`, "New comment by grace"},
		{source.ItemChange{Kind: "comments", New: 3, Last: last}, `{"comments":{"new":3,"last":` + comment + `}}`, "3 new comments"},
		{source.ItemChange{Kind: "away", Items: 1}, `{"away":{"items":1}}`, "1 item changed while you were away"},
		{source.ItemChange{Kind: "away", Items: 12}, `{"away":{"items":12}}`, "12 items changed while you were away"},
	} {
		got, err := json.Marshal(c.change)
		if err != nil || string(got) != c.json {
			t.Errorf("%s: %s %v", c.json, got, err)
		}
		var back source.ItemChange
		if err := json.Unmarshal([]byte(c.json), &back); err != nil {
			t.Fatal(err)
		}
		if again, _ := json.Marshal(back); back.Kind != c.change.Kind || !slices.Equal(again, got) {
			t.Errorf("%s: decoded %+v", c.json, back)
		}
		if text := c.change.Text(); text != c.text {
			t.Errorf("%s: %q", c.json, text)
		}
	}
}
