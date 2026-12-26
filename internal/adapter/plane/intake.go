package plane

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strconv"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	maxIntake    = 5000
	maxDetails   = 2000
	pendingCode  = -2
	untitledName = "Untitled"
)

var intakeCodes = map[source.IntakeStatus]int{ //nolint:gochecknoglobals // a fixed table that no code changes
	source.IntakePending: pendingCode, source.IntakeDeclined: -1, source.IntakeSnoozed: 0,
	source.IntakeAccepted: 1, source.IntakeDuplicate: 2,
}

// Intake reads each status, sorted by name. No statuses means pending.
func (t *tracker) Intake(ctx context.Context, p vendors.ProjectRef, statuses ...source.IntakeStatus) ([]source.IntakeItem, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return nil, err
	}
	if len(statuses) == 0 {
		statuses = []source.IntakeStatus{source.IntakePending}
	}
	statuses = slices.Clone(statuses)
	slices.Sort(statuses)
	out := []source.IntakeItem{}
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
			item := source.IntakeItem{ID: string(r.ID), WorkItemID: string(r.WorkItemID), Name: cmp.Or(r.Name, untitledName),
				Priority: priority(r.Priority), CreatedAt: parseTime(r.CreatedAt), Author: cmp.Or(d.names[author], author),
				Source: r.Source, Status: status}
			if item.CreatedAt.IsZero() {
				item.CreatedAt = t.env.Now()
			}
			switch status {
			case source.IntakePending:
				item.Status = ""
				pending[item.WorkItemID] = true
			case source.IntakeSnoozed:
				item.SnoozedUntil = parseTime(r.SnoozedTill)
			}
			out = append(out, item)
		}
		if status == source.IntakePending {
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
func (t *tracker) IntakeDetail(ctx context.Context, p vendors.ProjectRef, i source.IntakeItem) (source.IntakeDetail, error) {
	d, err := t.directory(ctx)
	if err != nil {
		return source.IntakeDetail{}, err
	}
	var r struct {
		Detail *struct {
			intakeDetail
			Labels []label `json:"labels"`
		} `json:"issue_detail"`
	}
	if err := t.get(ctx, t.projectPath(p)+"intake-issues/"+i.WorkItemID+"/", nil, &r); err != nil {
		return source.IntakeDetail{}, err
	}
	if r.Detail == nil {
		return source.IntakeDetail{}, vendors.Decoding("Plane gave no intake item")
	}
	html := ""
	if r.Detail.HTML != nil {
		html = *r.Detail.HTML
	}
	return source.IntakeDetail{Sequence: r.Detail.Sequence, Labels: labelNames(r.Detail.Labels),
		Body: markdown(html, func(id string) string { return d.names[id] })}, nil
}

// IntakeDetails leaves out a row with no description_html: the caller reads it alone.
func (t *tracker) IntakeDetails(ctx context.Context, p vendors.ProjectRef) (map[string]source.IntakeDetail, error) {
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
	out := map[string]source.IntakeDetail{}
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
		out[string(r.Issue)] = source.IntakeDetail{Sequence: r.Detail.Sequence, Labels: labels,
			Body: markdown(*r.Detail.HTML, func(id string) string { return d.names[id] })}
	}
	return out, nil
}

// IntakeNumbers reads at most maxDetails rows, as IntakeDetails.
func (t *tracker) IntakeNumbers(ctx context.Context, p vendors.ProjectRef) (map[string]int, error) {
	query := url.Values{"fields": {"issue,issue_detail"}}
	list, err := t.api.list(ctx, t.projectPath(p)+"intake-issues/", query, maxDetails, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[struct {
		Issue  ref          `json:"issue"`
		Detail intakeDetail `json:"issue_detail"`
	}](list)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, r := range found {
		if r.Issue != "" && r.Detail.Sequence > 0 {
			out[string(r.Issue)] = r.Detail.Sequence
		}
	}
	return out, nil
}

// CreateIntake uses v1: only v1 gives the number of the new item.
func (t *tracker) CreateIntake(ctx context.Context, p vendors.ProjectRef, d source.ItemDraft) (vendors.ItemRef, source.IntakeItem, error) {
	var none source.IntakeItem
	if d.Estimate != "" {
		return vendors.ItemRef{}, none, vendors.Unsupported(source.CapEstimate)
	}
	defer t.dropIndex(p.ID)
	var r struct {
		ID        ref    `json:"id"`
		Issue     ref    `json:"issue"`
		Source    string `json:"source"`
		CreatedAt string `json:"created_at"`
		Detail    struct {
			ID       ref    `json:"id"`
			Name     string `json:"name"`
			Sequence int    `json:"sequence_id"`
		} `json:"issue_detail"`
	}
	if err := t.post(ctx, t.projectPath(p)+"intake-issues/", map[string]any{"issue": itemBody(d)}, &r); err != nil {
		return vendors.ItemRef{}, none, t.intakeError(ctx, p, err)
	}
	work := string(cmp.Or(r.Issue, r.Detail.ID))
	if r.ID == "" || work == "" {
		return vendors.ItemRef{}, none, vendors.Decoding("Plane gave no id for the new intake item")
	}
	item, err := t.madeRef(ctx, p, work, r.Detail.Sequence)
	if err != nil {
		return vendors.ItemRef{}, none, err
	}
	made := source.IntakeItem{ID: string(r.ID), WorkItemID: work, Name: cmp.Or(r.Detail.Name, d.Title),
		CreatedAt: parseTime(r.CreatedAt), Source: r.Source}
	if made.CreatedAt.IsZero() {
		made.CreatedAt = t.env.Now()
	}
	return item, made, nil
}

// intakeError names an intake that is off. Plane gives no clear error for it, so the project tells.
func (t *tracker) intakeError(ctx context.Context, p vendors.ProjectRef, cause error) error {
	var r struct {
		Identifier string `json:"identifier"`
		IntakeView *bool  `json:"intake_view"`
	}
	if t.get(ctx, t.projectPath(p), nil, &r) != nil || r.IntakeView == nil || *r.IntakeView {
		return cause
	}
	return vendors.Vendor(vendors.CodeIntakeOff, "Intake is off for "+cmp.Or(r.Identifier, p.Key, "the project")+" in Plane.")
}

// Triage has the work item id in its path. The plain intake route refuses a status, so a status goes to /status/.
func (t *tracker) Triage(ctx context.Context, p vendors.ProjectRef, i source.IntakeItem, a source.IntakeAction) error {
	status := func(s source.IntakeStatus) map[string]any { return map[string]any{"status": intakeCodes[s]} }
	var body map[string]any // nil: delete
	switch a.Kind {
	case "update":
		item := vendors.ItemRef{Project: p, ID: i.WorkItemID}
		if err := t.Update(ctx, item, a.Patch); err != nil {
			return err
		}
		return t.Relate(ctx, item, source.RelationPatch{Add: a.Relations})
	case "delete":
	case "accept":
		body = status(source.IntakeAccepted)
	case "decline":
		body = status(source.IntakeDeclined)
	case "pending":
		body = status(source.IntakePending)
	case "snooze":
		body = status(source.IntakeSnoozed)
		body["snoozed_till"] = a.Until.UTC().Format("2006-01-02T15:04:05Z")
	case "duplicate":
		body = status(source.IntakeDuplicate)
		body["duplicate_to"] = a.DuplicateOf
	default:
		return vendors.Unsupported(source.CapIntake)
	}
	defer t.dropIndex(p.ID)
	path := t.projectPath(p) + "intake-issues/" + i.WorkItemID + "/"
	var err error
	if body == nil {
		err = t.delete(ctx, path)
	} else {
		err = t.patch(ctx, path+"status/", body)
	}
	if err == nil {
		t.with(p.ID, func(s *project) { delete(s.pending, i.WorkItemID) })
	}
	return err
}

func (t *tracker) IntakeURL(p vendors.ProjectRef) string { return t.api.projectWeb(p.ID) + "/intake" }
