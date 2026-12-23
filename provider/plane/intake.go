package plane

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strconv"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

const (
	maxIntake    = 5000
	maxDetails   = 2000
	pendingCode  = -2
	untitledName = "Untitled"
)

var intakeCodes = map[provider.IntakeStatus]int{
	provider.IntakePending: pendingCode, provider.IntakeDeclined: -1, provider.IntakeSnoozed: 0,
	provider.IntakeAccepted: 1, provider.IntakeDuplicate: 2,
}

// Intake reads each status, sorted by name. No statuses means pending.
func (t *tracker) Intake(ctx context.Context, p wire.ProjectRef, statuses ...provider.IntakeStatus) ([]provider.IntakeItem, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return nil, err
	}
	if len(statuses) == 0 {
		statuses = []provider.IntakeStatus{provider.IntakePending}
	}
	statuses = slices.Clone(statuses)
	slices.Sort(statuses)
	out := []provider.IntakeItem{}
	for _, status := range slices.Compact(statuses) {
		code, ok := intakeCodes[status]
		if !ok {
			continue
		}
		query := url.Values{"status": {strconv.Itoa(code)},
			"fields": {"id,name,priority,work_item_id,created_at,created_by_id,source,status,snoozed_till"}}
		list, err := t.api.listOffset(ctx, t.api.v2()+"/projects/"+p.ID+"/intake-issues/", query, 100, maxIntake)
		if err != nil {
			return nil, err
		}
		found, err := decodeRows[struct {
			ID          ref    `json:"id"`
			WorkItemID  ref    `json:"work_item_id"`
			Name        string `json:"name"`
			Priority    string `json:"priority"`
			CreatedAt   string `json:"created_at"`
			CreatedByID ref    `json:"created_by_id"`
			Source      string `json:"source"`
			SnoozedTill string `json:"snoozed_till"`
		}](list)
		if err != nil {
			return nil, err
		}
		pending := map[string]bool{}
		for _, r := range found {
			if r.WorkItemID == "" {
				continue
			}
			author := string(r.CreatedByID)
			item := provider.IntakeItem{ID: string(r.ID), WorkItemID: string(r.WorkItemID), Name: cmp.Or(r.Name, untitledName),
				Priority: priority(r.Priority), CreatedAt: parseTime(r.CreatedAt), Author: cmp.Or(d.names[author], author),
				Source: r.Source, Status: status}
			if item.CreatedAt.IsZero() {
				item.CreatedAt = t.env.Now()
			}
			switch status {
			case provider.IntakePending:
				item.Status = ""
				pending[item.WorkItemID] = true
			case provider.IntakeSnoozed:
				item.SnoozedUntil = parseTime(r.SnoozedTill)
			}
			out = append(out, item)
		}
		if status == provider.IntakePending {
			t.with(p.ID, func(s *project) { s.pending = pending })
		}
	}
	return out, nil
}

type intakeDetail struct {
	Sequence int     `json:"sequence_id"`
	HTML     *string `json:"description_html"`
}

// IntakeDetail uses the work item id. The work item routes do not give pending items.
func (t *tracker) IntakeDetail(ctx context.Context, p wire.ProjectRef, i provider.IntakeItem) (provider.IntakeDetail, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return provider.IntakeDetail{}, err
	}
	var r struct {
		Detail *struct {
			intakeDetail
			Labels []label `json:"labels"`
		} `json:"issue_detail"`
	}
	if err := t.get(ctx, t.projectPath(p)+"intake-issues/"+i.WorkItemID+"/", nil, &r); err != nil {
		return provider.IntakeDetail{}, err
	}
	if r.Detail == nil {
		return provider.IntakeDetail{}, provider.Decoding("Plane gave no intake item")
	}
	html := ""
	if r.Detail.HTML != nil {
		html = *r.Detail.HTML
	}
	return provider.IntakeDetail{Sequence: r.Detail.Sequence, Labels: labelNames(r.Detail.Labels),
		Body: markdown(html, func(id string) string { return d.names[id] })}, nil
}

// IntakeDetails leaves out a row with no description_html: the caller reads it alone.
func (t *tracker) IntakeDetails(ctx context.Context, p wire.ProjectRef) (map[string]provider.IntakeDetail, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return nil, err
	}
	query := url.Values{"fields": {"issue,status,issue_detail"}}
	list, err := t.api.list(ctx, t.projectPath(p)+"intake-issues/", query, maxDetails, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[struct {
		Issue  ref  `json:"issue"`
		Status *int `json:"status"`
		Detail struct {
			intakeDetail
			Labels []ref `json:"labels"`
		} `json:"issue_detail"`
	}](list)
	if err != nil {
		return nil, err
	}
	out := map[string]provider.IntakeDetail{}
	var names map[ref]string // the listing gives label ids
	for _, r := range found {
		if r.Issue == "" || r.Status == nil || *r.Status != pendingCode || r.Detail.HTML == nil {
			continue
		}
		if names == nil {
			names = map[ref]string{}
			labels, err := t.Labels(ctx, p)
			if err != nil && ctx.Err() != nil {
				return nil, err
			}
			for _, l := range labels {
				names[ref(l.ID)] = l.Name
			}
		}
		labels := []string{}
		for _, l := range r.Detail.Labels {
			if name := names[l]; name != "" {
				labels = append(labels, name)
			}
		}
		out[string(r.Issue)] = provider.IntakeDetail{Sequence: r.Detail.Sequence, Labels: labels,
			Body: markdown(*r.Detail.HTML, func(id string) string { return d.names[id] })}
	}
	return out, nil
}

func (t *tracker) IntakeURL(p wire.ProjectRef) string { return t.api.projectWeb(p.ID) + "/intake" }
