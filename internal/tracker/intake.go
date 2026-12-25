package tracker

import (
	"context"
	"fmt"
	"time"
)

// The states of an item in the intake. An accepted item has none.
const (
	triagePending   = "pending"
	triageSnoozed   = "snoozed"
	triageDeclined  = "declined"
	triageDuplicate = "duplicate"
)

// The actions of a triage.
const (
	TriageAccept    = "accept"
	TriageDecline   = "decline"
	TriageSnooze    = "snooze"
	TriageDuplicate = "duplicate"
	TriageDelete    = "delete"
	TriagePending   = "pending" // puts an item back into the intake
)

// Intake gives the items in the intake of a project, the newest first.
func (s *Store) Intake(ctx context.Context, project string) ([]Item, error) {
	q := s.reads(ctx)
	items, err := s.queryItems(ctx, q, true, `i.project_id = ? AND i.triage != '' AND i.deleted_at = 0 AND i.archived_at = 0
		ORDER BY i.created_at DESC, i.number DESC`, project)
	if err != nil {
		return nil, err
	}
	return items, fill(ctx, q, items)
}

// CreateIntake makes an item that waits in the intake.
type CreateIntake struct {
	Project, As string
	ItemDraft
}

func (op CreateIntake) apply(r *run) (Result, error) {
	it, err := r.createItem(op.Project, op.As, triagePending, op.ItemDraft)
	if err != nil {
		return Result{}, err
	}
	if _, err := r.event(it, IntakeCreated{Intake: it.ID, Title: it.Title}, it.Title); err != nil {
		return Result{}, err
	}
	if op.Epic != "" {
		return result(it), r.setEpic(it, op.Epic)
	}
	return result(it), nil
}

// TriageAction is what Triage does. Until is the end of a snooze, and DuplicateOf is the id of the original.
type TriageAction struct {
	Kind        string
	Until       time.Time
	DuplicateOf string
}

type Triage struct {
	Item string
	TriageAction
}

// triageChange is the new state of an item in the intake.
type triageChange struct {
	state, original string
	until           int64
}

func (op Triage) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	if it.Triage == "" && op.Kind != TriagePending {
		return Result{}, fmt.Errorf("%w: %s is not in the intake", ErrNotFound, it.Key)
	}
	if op.Kind == TriageDelete {
		return DeleteItem{Item: it.ID}.apply(r)
	}
	c, err := r.triage(it, op.TriageAction)
	if err != nil {
		return Result{}, err
	}
	if c.state == it.Triage && c.original == it.DuplicateOf && c.until == millis(it.SnoozedUntil) {
		return result(it), nil
	}
	me, err := r.me()
	if err != nil {
		return Result{}, err
	}
	now := millis(r.at)
	_, err = r.exec(`UPDATE items SET triage = ?, duplicate_of = ?, snoozed_until = ?, updated_at = ?, updated_by = ?,
		updated_agent = ?, activity_at = ? WHERE id = ?`, c.state, c.original, c.until, now, me.ID, r.agent, now, it.ID)
	if err != nil {
		return Result{}, err
	}
	r.touch(it.Project, it.ID)
	return result(it), r.triageRow(it, op.Kind, c)
}

// triage gives the state that the action makes.
func (r *run) triage(it Item, a TriageAction) (triageChange, error) {
	switch a.Kind {
	case TriageAccept:
		return triageChange{}, nil
	case TriagePending:
		return triageChange{state: triagePending}, nil
	case TriageDecline:
		return triageChange{state: triageDeclined}, nil
	case TriageSnooze:
		if !a.Until.After(r.at) {
			return triageChange{}, fmt.Errorf("%w: a snooze needs a time after now", ErrInvalid)
		}
		return triageChange{state: triageSnoozed, until: millis(a.Until)}, nil
	case TriageDuplicate:
		of, err := r.item(a.DuplicateOf)
		if err == nil && of.ID == it.ID {
			err = fmt.Errorf("%w: %s cannot be a duplicate of itself", ErrInvalid, it.Key)
		}
		return triageChange{state: triageDuplicate, original: of.ID}, err
	}
	return triageChange{}, fmt.Errorf("%w: no triage action %q", ErrInvalid, a.Kind)
}

func (r *run) triageRow(it Item, action string, c triageChange) error {
	commented := r.commented[it.ID]
	var err error
	switch action {
	case TriageAccept:
		_, err = r.event(it, IntakeAccepted{Intake: it.ID, Title: it.Title, Commented: commented}, it.Title)
	case TriageDecline:
		_, err = r.event(it, IntakeDeclined{Intake: it.ID, Title: it.Title, Commented: commented}, it.Title)
	case TriageSnooze:
		until := moment(c.until).Format(time.RFC3339)
		_, err = r.event(it, IntakeSnoozed{Intake: it.ID, Title: it.Title, Until: until}, it.Title)
	case TriageDuplicate:
		_, err = r.event(it, IntakeDuplicated{Intake: it.ID, Title: it.Title, Of: c.original}, it.Title)
	case TriagePending:
		_, err = r.event(it, IntakeUpdated{Intake: it.ID, Title: it.Title, Fields: []string{"triage"}}, it.Title)
	}
	return err
}
