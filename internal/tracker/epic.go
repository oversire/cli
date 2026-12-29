package tracker

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/oversire/cli/internal/core/event"
)

// The states of an epic, and the health of its updates.
const (
	EpicPlanned  = "planned"
	EpicActive   = "active"
	EpicPaused   = "paused"
	EpicDone     = "done"
	EpicCanceled = "canceled"
)

type Epic struct {
	ID, Project, Title, Goal string
	State, Health            string
	Lead                     Person
	StartDay, TargetDay      string
	// EventKey is the item of the event rows of the epic.
	EventKey             string
	CreatedAt, UpdatedAt time.Time
	Items                map[string]time.Time // the time of the link, by item id
}

// Epics gives the epics of a project in their order.
func (s *Store) Epics(ctx context.Context, project string) ([]Epic, error) {
	var out []Epic
	q := s.reads(ctx)
	err := each(ctx, q, func(rows *sql.Rows) error {
		var e Epic
		var created, updated int64
		err := rows.Scan(&e.ID, &e.Project, &e.Title, &e.Goal, &e.State, &e.Health, &e.Lead.ID, &e.Lead.Name, &e.Lead.User,
			&e.StartDay, &e.TargetDay, &e.EventKey, &created, &updated)
		e.CreatedAt, e.UpdatedAt, e.Items = moment(created), moment(updated), map[string]time.Time{}
		out = append(out, e)
		return err
	}, `SELECT e.id, e.project_id, e.title, e.goal, e.state, e.health, e.lead, COALESCE(p.name, ''), COALESCE(p.user, 0),
		e.start_day, e.target_day, e.event_key, e.created_at, e.updated_at FROM epics e LEFT JOIN people p ON p.id = e.lead
		WHERE e.project_id = ? AND e.deleted_at = 0 AND e.archived_at = 0 ORDER BY e.sort, e.created_at, e.rowid`, project)
	if err != nil {
		return nil, err
	}
	at := map[string]map[string]time.Time{}
	for _, e := range out {
		at[e.ID] = e.Items
	}
	err = each(ctx, q, func(rows *sql.Rows) error {
		var epic, item string
		var linked int64
		err := rows.Scan(&epic, &item, &linked)
		if items := at[epic]; items != nil {
			items[item] = moment(linked)
		}
		return err
	}, `SELECT ei.epic_id, ei.item_id, ei.linked_at FROM epics e JOIN epic_items ei ON ei.epic_id = e.id
		JOIN items i ON i.id = ei.item_id
		WHERE e.project_id = ? AND i.deleted_at = 0 AND i.archived_at = 0 AND i.triage = ''`, project)
	return out, err
}

// EpicDraft is a new epic. Lead is the id of a person.
type EpicDraft struct {
	Title, Goal         string
	State               string // "": planned
	Lead                string
	StartDay, TargetDay string
}

// EpicPatch changes the given fields. Cause is the reason of a change of the state.
type EpicPatch struct {
	Title, Goal, State, Lead, StartDay, TargetDay *string

	Cause Cause
}

type CreateEpic struct {
	Project, As string
	EpicDraft
}

type EditEpic struct {
	Epic string
	EpicPatch
}

// SetEpic links the item to the epic, in place of its epic. An empty Epic removes the link.
type SetEpic struct{ Item, Epic string }

// PostUpdate adds a note to the epic. A Health also sets the health of the epic.
type PostUpdate struct{ Epic, Health, Body string }

// epicRow is what an operation needs of an epic.
type epicRow struct {
	id, project, projectKey, title, goal, state, lead, startDay, targetDay, eventKey string
}

func (e epicRow) result() Result {
	return Result{ID: e.id, Key: e.eventKey, Project: e.project, Epic: e.id}
}

func (r *run) epic(ref string) (epicRow, error) {
	id, err := r.id(ref)
	if err != nil {
		return epicRow{}, err
	}
	e := epicRow{id: id}
	err = r.tx.QueryRowContext(r.tx.Context(), `SELECT e.project_id, p.key, e.title, e.goal, e.state, e.lead, e.start_day,
		e.target_day, e.event_key FROM epics e JOIN projects p ON p.id = e.project_id WHERE e.id = ? AND e.deleted_at = 0`,
		id).Scan(&e.project, &e.projectKey, &e.title, &e.goal, &e.state, &e.lead, &e.startDay, &e.targetDay, &e.eventKey)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return e, fmt.Errorf("%w: epic %s", ErrNotFound, id)
	case err != nil:
		return e, fmt.Errorf("tracker: epic: %w", err)
	}
	return e, nil
}

func (r *run) epicEvent(e epicRow, k event.Kind, summary string) error {
	r.touch(e.project, "")
	_, err := r.emit(e.projectKey, k, event.Subject{Item: e.eventKey, Summary: summary})
	return err
}

// checkEpic checks the values that a draft and a patch share.
func (r *run) checkEpic(e epicRow) error {
	switch e.state {
	case EpicPlanned, EpicActive, EpicPaused, EpicDone, EpicCanceled:
	default:
		return fmt.Errorf("%w: no epic state %q", ErrInvalid, e.state)
	}
	if e.title == "" {
		return fmt.Errorf("%w: the epic has no title", ErrInvalid)
	}
	if e.lead != "" {
		if err := r.known("people", []string{e.lead}); err != nil {
			return err
		}
	}
	return errors.Join(checkDay(e.startDay), checkDay(e.targetDay))
}

func (op CreateEpic) apply(r *run) (Result, error) {
	p, err := r.project(op.Project)
	if err != nil {
		return Result{}, err
	}
	e := epicRow{id: uuid.NewString(), project: p.id, projectKey: p.key, title: strings.TrimSpace(op.Title), goal: op.Goal,
		state: cmp.Or(op.State, EpicPlanned), lead: op.Lead, startDay: op.StartDay, targetDay: op.TargetDay}
	if err := r.checkEpic(e); err != nil {
		return Result{}, err
	}
	// The key is that of a linked epic with the account id, so the rows of a moved epic stay with it.
	sum := sha256.Sum256([]byte(accountID + "/" + e.project + e.id))
	e.eventKey = "EPIC-" + strings.ToUpper(hex.EncodeToString(sum[:])[:12])
	_, err = r.exec(`INSERT INTO epics (id, project_id, title, goal, state, lead, start_day, target_day, event_key, sort,
		created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(sort), 0) + 1 FROM epics), ?, ?)`,
		e.id, e.project, e.title, e.goal, e.state, e.lead, e.startDay, e.targetDay, e.eventKey, millis(r.at), millis(r.at))
	if err != nil {
		return Result{}, err
	}
	k := EpicCreated{Epic: e.id, Title: e.title}
	if e.targetDay != "" {
		k.TargetDate = e.targetDay + "T00:00:00Z"
	}
	if err := r.epicEvent(e, k, e.title); err != nil {
		return Result{}, err
	}
	return e.result(), r.name(op.As, e.result())
}

func (op EditEpic) apply(r *run) (Result, error) {
	e, err := r.epic(op.Epic)
	if err != nil {
		return Result{}, err
	}
	var set columns
	var fields []string
	old := e
	for _, f := range []struct {
		name, column string
		value        *string
		at           *string
	}{
		{"title", "title", op.Title, &e.title}, {"goal", "goal", op.Goal, &e.goal}, {"state", "state", op.State, &e.state},
		{"targetDate", "target_day", op.TargetDay, &e.targetDay}, {"startDate", "start_day", op.StartDay, &e.startDay},
		{"lead", "lead", op.Lead, &e.lead},
	} {
		if f.value == nil || *f.value == *f.at {
			continue
		}
		*f.at = *f.value
		set.set(f.column, *f.value)
		fields = append(fields, f.name)
	}
	if fields == nil {
		return e.result(), nil
	}
	if err := r.checkEpic(e); err != nil {
		return Result{}, err
	}
	set.set("updated_at", millis(r.at))
	if err := r.update("epics", e.id, set); err != nil {
		return Result{}, err
	}
	closed := e.state != old.state && slices.Contains([]string{EpicDone, EpicCanceled}, e.state)
	if closed {
		fields = slices.DeleteFunc(fields, func(f string) bool { return f == "state" })
		if err := r.closed(e, op.Cause.Reason); err != nil {
			return Result{}, err
		}
	}
	if len(fields) == 0 {
		return e.result(), nil
	}
	k := EpicUpdated{Epic: e.id, Title: e.title, Fields: fields}
	summary := e.title + " updated: " + strings.Join(fields, ", ")
	if e.state != old.state && !closed {
		k.State, k.Reason = e.state, op.Cause.Reason
		if op.Cause.Text != "" {
			summary += ". " + op.Cause.Text
		}
	}
	return e.result(), r.epicEvent(e, k, summary)
}

// closed writes the row of a close, with the number of the items that are still open.
func (r *run) closed(e epicRow, reason string) error {
	k := EpicClosed{Epic: e.id, Title: e.title, State: e.state, Reason: reason}
	err := r.tx.QueryRowContext(r.tx.Context(), `SELECT COUNT(*) FROM epic_items ei JOIN items i ON i.id = ei.item_id
		LEFT JOIN statuses s ON s.id = i.status_id WHERE ei.epic_id = ? AND i.deleted_at = 0 AND i.archived_at = 0
		AND i.triage = '' AND COALESCE(s.grp, '') NOT IN ('completed', 'cancelled')`, e.id).Scan(&k.Open)
	if err != nil {
		return fmt.Errorf("tracker: open items: %w", err)
	}
	return r.epicEvent(e, k, e.title+" "+e.state)
}

func (op SetEpic) apply(r *run) (Result, error) {
	it, err := r.item(op.Item)
	if err != nil {
		return Result{}, err
	}
	return result(it), r.setEpic(it, op.Epic)
}

func (r *run) setEpic(it Item, ref string) error {
	var to epicRow
	if ref != "" {
		var err error
		if to, err = r.epic(ref); err != nil {
			return err
		}
		if to.project != it.Project {
			return fmt.Errorf("%w: the epic %s", ErrOtherProject, to.title)
		}
	}
	if to.id == it.Epic {
		return nil
	}
	var from epicRow
	if it.Epic != "" {
		err := r.tx.QueryRowContext(r.tx.Context(), "SELECT id, title, event_key FROM epics WHERE id = ?", it.Epic).
			Scan(&from.id, &from.title, &from.eventKey)
		if err != nil {
			return fmt.Errorf("tracker: epic: %w", err)
		}
	}
	if _, err := r.exec("DELETE FROM epic_items WHERE item_id = ?", it.ID); err != nil {
		return err
	}
	key, _, _ := strings.Cut(it.Key, "-")
	// The parent of an epic row is the epic.
	row := func(e epicRow, k event.Kind, summary string) error {
		_, err := r.emit(key, k, event.Subject{Item: it.Key, Parent: e.eventKey, Summary: summary})
		return err
	}
	if from.id != "" {
		if err := row(from, EpicItemRemoved{Epic: from.id, Title: from.title, To: to.title}, "Removed from "+from.title); err != nil {
			return err
		}
	}
	if to.id != "" {
		if _, err := r.exec("INSERT INTO epic_items (item_id, epic_id, linked_at) VALUES (?, ?, ?)", it.ID, to.id, millis(r.at)); err != nil {
			return err
		}
		if err := row(to, EpicItemAdded{Epic: to.id, Title: to.title, From: from.title}, "Added to "+to.title); err != nil {
			return err
		}
	}
	return r.activity(it)
}

func (op PostUpdate) apply(r *run) (Result, error) {
	e, err := r.epic(op.Epic)
	if err != nil {
		return Result{}, err
	}
	healths := []string{"", "on_track", "at_risk", "off_track"}
	if !slices.Contains(healths, op.Health) || strings.TrimSpace(op.Body) == "" {
		return Result{}, fmt.Errorf("%w: an update needs a text and the health on_track, at_risk, off_track or none", ErrInvalid)
	}
	me, err := r.me()
	if err != nil {
		return Result{}, err
	}
	id := uuid.NewString()
	_, err = r.exec("INSERT INTO epic_updates (id, epic_id, health, body, author, agent, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		id, e.id, op.Health, op.Body, me.ID, r.agent, millis(r.at))
	if err != nil {
		return Result{}, err
	}
	var set columns
	fields := []string{"note"}
	if op.Health != "" {
		set.set("health", op.Health)
		fields = []string{"health", "note"}
	}
	set.set("updated_at", millis(r.at))
	if err := r.update("epics", e.id, set); err != nil {
		return Result{}, err
	}
	k := EpicUpdated{Epic: e.id, Title: e.title, Fields: fields, Health: op.Health}
	return Result{ID: id, Key: e.eventKey}, r.epicEvent(e, k, e.title+" updated: "+strings.Join(fields, ", "))
}
