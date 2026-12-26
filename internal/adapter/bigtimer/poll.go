package bigtimer

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/vendors"
)

const maxChangePages = 20

// change is one row of the change feed. An upsert has its record. A delete has only the uuid and the version.
type change struct {
	Entity  string  `json:"entity"`
	Op      string  `json:"op"`
	UUID    string  `json:"uuid"`
	Version int     `json:"version"`
	Record  *record `json:"record"`
}

// record holds the fields of an issue, a comment and a link.
type record struct {
	UUID      string    `json:"uuid"`
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	Project   string    `json:"project_uuid"` // issue
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	Issue     string    `json:"issue_uuid"` // comment
	From      string    `json:"from_uuid"`  // link
	To        string    `json:"to_uuid"`
}

type changesPage struct {
	Changes    []change  `json:"changes"`
	Next       int64     `json:"next"`
	More       bool      `json:"more"`
	Head       int64     `json:"head"`
	ServerTime time.Time `json:"server_time"`
}

func (t *tracker) changes(ctx context.Context, since int64, limit int) (changesPage, error) {
	var page changesPage
	err := t.get(ctx, "/v1/changes", url.Values{
		"since": {strconv.FormatInt(since, 10)}, "limit": {strconv.Itoa(limit)}, "entity": {"issue,issue_comment,issue_relation"},
	}, &page)
	return page, err
}

func cursor(seq int64) vendors.Cursor { return vendors.Cursor(strconv.FormatInt(seq, 10)) }

// baseline starts at the head of the feed with no events.
func (t *tracker) baseline(ctx context.Context) (vendors.EventPage, error) {
	page, err := t.changes(ctx, 0, 1)
	if err != nil {
		return vendors.EventPage{}, err
	}
	return vendors.EventPage{Cursor: cursor(page.Head), Baseline: true}, nil
}

// poll holds the state of one Poll.
type poll struct {
	t        *tracker
	at       time.Time // server_time of the page
	projects bool      // the projects were read
	baseline bool      // a change that the events cannot name
	seen     map[string]bool
	out      []vendors.ProviderEvent
}

// Poll reads the change feed. The cursor is its seq.
func (t *tracker) Poll(ctx context.Context, since vendors.Cursor) (vendors.EventPage, error) {
	seq, err := strconv.ParseInt(string(since), 10, 64)
	if err != nil {
		return t.baseline(ctx)
	}
	var feed []changesPage
	for more := true; more; {
		page, err := t.changes(ctx, seq, pageSize)
		if vendors.Code(err) == "cursor_expired" {
			return t.baseline(ctx)
		}
		if err != nil {
			return vendors.EventPage{}, err
		}
		feed, seq, more = append(feed, page), page.Next, page.More
		if more && len(feed) == maxChangePages {
			return vendors.EventPage{Cursor: cursor(page.Head), Baseline: true}, nil
		}
	}
	p := &poll{t: t, seen: map[string]bool{}}
	for _, page := range feed {
		p.at = page.ServerTime
		if p.at.IsZero() {
			p.at = t.c.now()
		}
		for _, c := range page.Changes {
			if err := p.add(ctx, c); err != nil {
				return vendors.EventPage{}, err
			}
		}
	}
	return vendors.EventPage{Events: p.out, Cursor: cursor(seq), Baseline: p.baseline}, nil
}

func (p *poll) add(ctx context.Context, c change) error {
	if c.Record != nil {
		c.UUID, c.Version = c.Record.UUID, c.Record.Version
	}
	action := "updated"
	switch {
	case c.Op == "delete":
		action = "deleted"
	case c.Version == 1:
		action = "created"
	}
	id := vendorID + "-" + c.Entity + "-" + c.UUID + "-v" + strconv.Itoa(c.Version)
	switch {
	case c.Entity == "issue_relation":
		return p.link(ctx, id, c)
	case c.Record == nil:
		p.deleted(id, c)
	case c.Entity == "issue":
		return p.issue(ctx, id, action, c.Record)
	case c.Entity == "issue_comment":
		t := p.t
		t.mu.Lock()
		t.commentIssues[c.UUID] = c.Record.Issue
		t.mu.Unlock()
		k, ok, err := t.known(ctx, c.Record.Issue)
		if ok {
			p.emit(id, kindOf(k, "comment"), action, c.Record.Issue, k, c.Record.UpdatedAt, "")
		}
		return err
	}
	return nil
}

// A change of a comment on an epic is a change of the epic: it can change the health.
func kindOf(k knownIssue, kind string) string {
	if k.epic {
		return "epic"
	}
	return kind
}

func (p *poll) emit(id, kind, action, issueID string, k knownIssue, at time.Time, title string) {
	if p.seen[id] {
		return
	}
	p.seen[id] = true
	e := vendors.ProviderEvent{
		ID: id, Schema: 1, Provider: vendorID, Account: p.t.account, Kind: kind, Action: action,
		Subject: session.ItemSubject(p.t.ref(issueID, k)), At: at,
	}
	if title != "" {
		e.Summary = &vendors.EventSummary{Title: title}
	}
	p.out = append(p.out, e)
}

func (p *poll) issue(ctx context.Context, id, action string, r *record) error {
	t := p.t
	t.mu.Lock()
	prefix := t.prefixes[r.Project]
	t.mu.Unlock()
	if prefix == "" && !p.projects {
		p.projects = true
		if _, err := t.Projects(ctx); err != nil {
			return err
		}
		t.mu.Lock()
		prefix = t.prefixes[r.Project]
		t.mu.Unlock()
	}
	if prefix == "" {
		return nil // nobody reads this project
	}
	k := knownIssue{prefix + "-" + strconv.Itoa(r.Number), r.Project, r.Kind == "epic"}
	t.mu.Lock()
	t.issues[r.UUID] = k
	if k.epic {
		t.epicIDs[k.key] = r.UUID
	}
	t.mu.Unlock()
	p.emit(id, kindOf(k, "item"), action, r.UUID, k, r.UpdatedAt, r.Title)
	return nil
}

// link gives one event for each of the two issues, and moves their activity.
func (p *poll) link(ctx context.Context, id string, c change) error {
	t, at := p.t, p.at
	t.mu.Lock()
	if r := c.Record; r != nil {
		t.links[c.UUID], at = [2]string{r.From, r.To}, r.UpdatedAt
	}
	ends, ok := t.links[c.UUID]
	t.mu.Unlock()
	if !ok {
		return nil
	}
	for _, end := range ends {
		k, ok, err := t.known(ctx, end)
		if err != nil {
			return err
		}
		if !ok || k.epic {
			continue
		}
		t.mu.Lock()
		if at.After(t.touched[end]) {
			t.touched[end] = at
		}
		t.mu.Unlock()
		p.emit(id+"-"+end, "item", "updated", end, k, at, "")
	}
	return nil
}

// deleted names the issue from the known data: the row has only the uuid and the version.
func (p *poll) deleted(id string, c change) {
	t := p.t
	issueID := c.UUID
	t.mu.Lock()
	if c.Entity == "issue_comment" {
		issueID = t.commentIssues[c.UUID]
	}
	k, ok := t.issues[issueID]
	t.mu.Unlock()
	switch {
	case c.Entity == "issue" && !ok:
		p.baseline = true // the row has no project, so each project is read again
	case c.Entity == "issue":
		p.emit(id, kindOf(k, "item"), "deleted", issueID, k, p.at, "")
	case c.Entity == "issue_comment" && ok:
		p.emit(id, kindOf(k, "comment"), "deleted", issueID, k, p.at, "")
	}
}

// known gives the key and the project of an issue. A miss reads the issue. A 404 gives false.
func (t *tracker) known(ctx context.Context, id string) (knownIssue, bool, error) {
	t.mu.Lock()
	k, ok := t.issues[id]
	t.mu.Unlock()
	if ok {
		return k, true, nil
	}
	r, err := t.row(ctx, id)
	if errors.Is(err, vendors.ErrNotFound) {
		return k, false, nil
	}
	return knownIssue{r.Key, r.Project, r.Kind == "epic"}, err == nil, err
}
