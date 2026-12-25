package tracker

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

var keyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,11}$`)

// The groups of a status.
const (
	GroupBacklog   = "backlog"
	GroupUnstarted = "unstarted"
	GroupStarted   = "started"
	GroupCompleted = "completed"
	GroupCancelled = "cancelled"
)

type Project struct {
	ID, Key, Name, Description       string
	OldKeys                          []string
	Lead, DefaultAssignee            Person
	Logo                             Logo
	Features                         map[string]bool
	ArchivedAt, CreatedAt, UpdatedAt time.Time
}

type Logo struct {
	Kind  string `json:"kind"` // emoji, icon, image
	Value string `json:"value"`
	Color string `json:"color,omitempty"`
}

type Status struct{ ID, Name, Color, Group string }

type Label struct{ ID, Name, Color string }

type Person struct {
	ID, Name string
	User     bool // the user of the store
}

// Projects gives each built-in project, the archived ones too, in the order of the keys.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	var out []Project
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var (
			p                          Project
			oldKeys, logo, features    string
			archived, created, updated int64
		)
		err := rows.Scan(&p.ID, &p.Key, &p.Name, &p.Description, &oldKeys, &p.Lead.ID, &p.Lead.Name, &p.Lead.User,
			&p.DefaultAssignee.ID, &p.DefaultAssignee.Name, &p.DefaultAssignee.User, &logo, &features, &archived, &created,
			&updated)
		if err != nil {
			return err
		}
		p.ArchivedAt, p.CreatedAt, p.UpdatedAt = moment(archived), moment(created), moment(updated)
		p.Features = map[string]bool{}
		err = errors.Join(json.Unmarshal([]byte(oldKeys), &p.OldKeys), json.Unmarshal([]byte(features), &p.Features),
			json.Unmarshal([]byte(cmp.Or(logo, "{}")), &p.Logo))
		out = append(out, p)
		return err
	}, `SELECT p.id, p.key, p.name, p.description, p.old_keys, p.lead, COALESCE(l.name, ''), COALESCE(l.user, 0),
		p.default_assignee, COALESCE(d.name, ''), COALESCE(d.user, 0), p.logo, p.features, p.archived_at, p.created_at,
		p.updated_at
		FROM projects p LEFT JOIN people l ON l.id = p.lead LEFT JOIN people d ON d.id = p.default_assignee
		WHERE p.account = ? ORDER BY p.key`, account)
	return out, err
}

// Statuses gives the statuses of a project in their order.
func (s *Store) Statuses(ctx context.Context, project string) ([]Status, error) {
	var out []Status
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var st Status
		err := rows.Scan(&st.ID, &st.Name, &st.Color, &st.Group)
		out = append(out, st)
		return err
	}, "SELECT id, name, color, grp FROM statuses WHERE project_id = ? ORDER BY sort", project)
	return out, err
}

func (s *Store) Labels(ctx context.Context, project string) ([]Label, error) {
	var out []Label
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var l Label
		err := rows.Scan(&l.ID, &l.Name, &l.Color)
		out = append(out, l)
		return err
	}, "SELECT id, name, color FROM labels WHERE project_id = ? ORDER BY name", project)
	return out, err
}

// People gives each person of the store, the user first.
func (s *Store) People(ctx context.Context) ([]Person, error) {
	var out []Person
	err := each(ctx, s.reads(ctx), func(rows *sql.Rows) error {
		var p Person
		err := rows.Scan(&p.ID, &p.Name, &p.User)
		out = append(out, p)
		return err
	}, "SELECT id, name, user FROM people ORDER BY user DESC, name")
	return out, err
}

// EnsureUser gives the user of the store, and makes it with this name when there is none. "" takes the name of the OS.
func (s *Store) EnsureUser(ctx context.Context, name string) (p Person, err error) {
	err = s.db.Tx(ctx, func(tx *store.Tx) error {
		p, err = ensureUser(tx, name)
		return err
	})
	return p, err
}

// ProjectDraft is a new project. Lead and DefaultAssignee are ids of people.
type ProjectDraft struct {
	Key, Name, Description string
	Lead, DefaultAssignee  string
	Logo                   Logo
}

// ProjectPatch changes the given fields. A Logo with no kind removes the logo.
type ProjectPatch struct {
	Name, Description     *string
	Lead, DefaultAssignee *string
	Logo                  *Logo
	Features              map[string]bool // nil: no change
}

type (
	CreateProject struct{ ProjectDraft }
	EditProject   struct {
		ID string
		ProjectPatch
	}
	ArchiveProject struct {
		ID string
		On bool
	}
	AddStatus struct{ Project, Name, Group, Color string }
	AddLabel  struct{ Project, As, Name, Color string }
)

func (r *run) newStatus(project, name, group, color string) (string, error) {
	id := uuid.NewString()
	_, err := r.exec(`INSERT INTO statuses (id, project_id, name, color, grp, sort)
		VALUES (?, ?, ?, ?, ?, (SELECT COUNT(*) FROM statuses WHERE project_id = ?))`, id, project, name, color, group, project)
	return id, err
}

func (op CreateProject) apply(r *run) (Result, error) {
	key := strings.ToUpper(op.Key)
	if !keyPattern.MatchString(key) {
		return Result{}, fmt.Errorf("%w: the key %q must have 1 to 12 letters and digits and start with a letter", ErrInvalid, op.Key)
	}
	name := strings.TrimSpace(op.Name)
	if name == "" {
		return Result{}, fmt.Errorf("%w: the project has no name", ErrInvalid)
	}
	var taken bool
	err := r.tx.QueryRowContext(r.tx.Context(), `SELECT EXISTS(SELECT 1 FROM projects
		WHERE account = ? AND (key = ? OR EXISTS(SELECT 1 FROM json_each(old_keys) WHERE value = ?)))`, account, key, key).Scan(&taken)
	if err != nil {
		return Result{}, fmt.Errorf("tracker: key: %w", err)
	}
	if taken {
		return Result{}, fmt.Errorf("%w: %s", ErrKeyTaken, key)
	}
	id := uuid.NewString()
	_, err = r.exec(`INSERT INTO projects (id, account, key, name, description, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id, account, key, name, op.Description, millis(r.at), millis(r.at))
	if err != nil {
		return Result{}, err
	}
	for _, st := range [][3]string{
		{"Backlog", GroupBacklog, "#999999"}, {"Todo", GroupUnstarted, "#56B4E9"}, {"In Progress", GroupStarted, "#E69F00"},
		{"Blocked", GroupStarted, "#D55E00"}, {"Needs Review", GroupStarted, "#CC79A7"}, {"Done", GroupCompleted, "#009E73"},
		{"Cancelled", GroupCancelled, "#666666"},
	} {
		if _, err := r.newStatus(id, st[0], st[1], st[2]); err != nil {
			return Result{}, err
		}
	}
	// The rest of the draft has the checks of an edit.
	logo := &op.Logo
	if err := r.editProject(id, ProjectPatch{Lead: &op.Lead, DefaultAssignee: &op.DefaultAssignee, Logo: logo}); err != nil {
		return Result{}, err
	}
	r.touch(id, "")
	_, err = r.emit(key, ProjectCreated{Project: id, Name: name}, event.Subject{Summary: name})
	return Result{ID: id, Key: key}, err
}

// projectRow is what an operation needs of a project.
type projectRow struct {
	id, key, name, defaultAssignee string
	archived                       bool
}

func (r *run) project(id string) (projectRow, error) {
	p := projectRow{id: id}
	err := r.tx.QueryRowContext(r.tx.Context(), `SELECT key, name, default_assignee, archived_at != 0 FROM projects
		WHERE id = ? AND account = ?`, id, account).Scan(&p.key, &p.name, &p.defaultAssignee, &p.archived)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return p, fmt.Errorf("%w: project %s", ErrNotFound, id)
	case err != nil:
		return p, fmt.Errorf("tracker: project: %w", err)
	}
	return p, nil
}

func (r *run) editProject(id string, p ProjectPatch) error {
	var c columns
	if p.Name != nil {
		name := strings.TrimSpace(*p.Name)
		if name == "" {
			return fmt.Errorf("%w: the project has no name", ErrInvalid)
		}
		c.set("name", name)
	}
	if p.Description != nil {
		c.set("description", *p.Description)
	}
	for column, person := range map[string]*string{"lead": p.Lead, "default_assignee": p.DefaultAssignee} {
		if person == nil {
			continue
		}
		if *person != "" {
			if err := r.known("people", []string{*person}); err != nil {
				return err
			}
		}
		c.set(column, *person)
	}
	if p.Logo != nil {
		logo := ""
		if p.Logo.Kind != "" {
			b, _ := json.Marshal(p.Logo) // strings always marshal
			logo = string(b)
		}
		c.set("logo", logo)
	}
	if p.Features != nil {
		b, _ := json.Marshal(p.Features) // bools always marshal
		c.set("features", string(b))
	}
	c.set("updated_at", millis(r.at))
	return r.update("projects", id, c)
}

func (op EditProject) apply(r *run) (Result, error) {
	p, err := r.project(op.ID)
	if err != nil {
		return Result{}, err
	}
	r.touch(p.id, "")
	return Result{ID: p.id, Key: p.key}, r.editProject(p.id, op.ProjectPatch)
}

func (op ArchiveProject) apply(r *run) (Result, error) {
	p, err := r.project(op.ID)
	if err != nil || p.archived == op.On {
		return Result{ID: p.id, Key: p.key}, err
	}
	at := int64(0)
	if op.On {
		at = millis(r.at)
	}
	if _, err := r.exec("UPDATE projects SET archived_at = ?, updated_at = ? WHERE id = ?", at, millis(r.at), p.id); err != nil {
		return Result{}, err
	}
	r.touch(p.id, "")
	_, err = r.emit(p.key, ProjectArchived{Project: p.id, Name: p.name, Archived: op.On}, event.Subject{Summary: p.name})
	return Result{ID: p.id, Key: p.key}, err
}

func (op AddStatus) apply(r *run) (Result, error) {
	p, err := r.project(op.Project)
	if err != nil {
		return Result{}, err
	}
	switch op.Group {
	case GroupBacklog, GroupUnstarted, GroupStarted, GroupCompleted, GroupCancelled:
	default:
		return Result{}, fmt.Errorf("%w: no status group %q", ErrInvalid, op.Group)
	}
	if strings.TrimSpace(op.Name) == "" {
		return Result{}, fmt.Errorf("%w: the status has no name", ErrInvalid)
	}
	id, err := r.newStatus(p.id, strings.TrimSpace(op.Name), op.Group, op.Color)
	r.touch(p.id, "")
	return Result{ID: id, Key: p.key}, err
}

func (op AddLabel) apply(r *run) (Result, error) {
	p, err := r.project(op.Project)
	if err != nil {
		return Result{}, err
	}
	name := strings.TrimSpace(op.Name)
	if name == "" {
		return Result{}, fmt.Errorf("%w: the label has no name", ErrInvalid)
	}
	id := uuid.NewString()
	if _, err = r.exec("INSERT INTO labels (id, project_id, name, color) VALUES (?, ?, ?, ?)", id, p.id, name, op.Color); err != nil {
		return Result{}, err
	}
	r.touch(p.id, "")
	res := Result{ID: id, Key: p.key, Project: p.id}
	return res, r.name(op.As, res)
}
