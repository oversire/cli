// Package event keeps the history of the work: one row for each change, in the main database.
package event

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/obs"
	"github.com/oversire/cli/internal/core/store"
)

const (
	// The limits of a row are those of the wire contract (event.json).
	MaxSummary = 200
	MaxPayload = 4096
	// maxCauses stops consumers that cause each other without an end.
	maxCauses = 16
	topic     = "event" // the store topic of a new row
)

var (
	ErrBadEvent = errors.New("event: bad event")
	ErrTooDeep  = errors.New("event: too many causes")

	idPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]*:.+$`)
	kindPattern = regexp.MustCompile(`^[a-z]+(\.[a-z_]+)+$`)
	keyPattern  = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]*$`)
)

// Kind is the typed payload of a row. It marshals to a JSON object, or to null for no payload.
type Kind interface{ Kind() string }

// human: a person (the user, or a tracker member). agent: a coding agent. system: the daemon or the app on its own
// (queue, runbook, automation). provider: a vendor system (github-actions).
//
//contract:event
type ActorType string

const (
	ActorHuman    ActorType = "human"
	ActorAgent    ActorType = "agent"
	ActorSystem   ActorType = "system"
	ActorProvider ActorType = "provider"
)

// Actor says who did it. Machine is for a row with no machine.
type Actor struct {
	Type                         ActorType
	Name, OnBehalf, Via, Machine string
}

// An Event before the home daemon gets it: no seq, no seenAt. The body of POST /v1/events.
//
//contract:event EventDraft
type Draft struct {
	// <source>:<native id>, for example git:9d1e07a2:refs/heads/oversire-374 or gha:812:1:completed. A poll and a
	// webhook of the same change give the same id. A repeat is a no-op.
	ID string `json:"id" contract:"maxLength=300 pattern=^[a-z][a-z0-9-]*:.+$"`
	// When it happened. An outbox keeps this time.
	At   time.Time `json:"at"`
	Kind string    `json:"kind" contract:"ref=Kind"`
	// Absent when no rule finds one.
	Item string `json:"item,omitempty" contract:"ref=Key"`
	// Set at write time when known. The item_links table corrects it later.
	ParentItem string `json:"parentItem,omitempty" contract:"ref=Key"`
	// The tracker project, for example oversire.
	Project string `json:"project,omitempty"`
	// owner/name, for example oversire/cli.
	Repo string `json:"repo,omitempty"`
	// The machine where it happened, for example mini.
	Machine string `json:"machine,omitempty"`
	// The adapter of a provider row (plane, github). Absent for local sources.
	Provider string `json:"provider,omitempty"`
	// The session key or id, for example work:OVERSIRE-374.
	Session string `json:"session,omitempty"`
	// Pairs rows: wait.started with wait.ended, turn.started with turn.ended.
	Corr      string    `json:"corr,omitempty"`
	ActorType ActorType `json:"actorType"`
	// An email, harness/model (claude/opus-5-5), queue, runbook:<name>, github-actions.
	Actor string `json:"actor" contract:"minLength=1"`
	// The human who started it, for agent and system rows.
	OnBehalf string `json:"onBehalf,omitempty"`
	// hook, git, app@<machine>, cli, cli@<machine> (an `oversire` command on another machine), web (a browser on
	// this machine), web@<browser> (a paired browser), mcp@<key> (an MCP client with an access key), poll, webhook,
	// daemon.
	Via string `json:"via" contract:"minLength=1"`
	// At most 200 code points. The only text that leaves the home daemon, and only when private is false.
	Summary string `json:"summary" contract:"maxLength=200"`
	// The fields of the kind (event-kinds.json). At most 4 KB. Kept 90 days on the home, never mirrored.
	Payload json.RawMessage `json:"payload,omitempty" contract:"type=object"`
	// True for prompt text: the summary does not leave the user's Macs either. Absent means false.
	Private bool `json:"private,omitempty" contract:"const=true"`
	// 32 lower case hex characters. The piece of work that made the row. The log lines of that work have the same
	// trace.
	Trace string `json:"trace,omitempty"` // the work that made the row
	// The id of the event that caused this row.
	Cause string `json:"cause,omitempty"` // the id of the event that caused the row
}

// EventDraft is Draft, as the name of the field that Record embeds.
type EventDraft = Draft

// One row of the events table. An EventDraft plus seq and seenAt.
//
//contract:event Event id:ref=EventDraft/properties/id actor,at,cause,corr,item,machine,onBehalf,parentItem,payload,private,project,provider,repo,session,summary,trace,via:nodoc
type Record struct {
	// The row number on the daemon that answers. Only a cursor: each daemon has its own.
	Seq int64 `json:"seq" contract:"minimum=1"`
	// When the daemon that answers got it.
	SeenAt time.Time `json:"seenAt"`
	EventDraft
}

// The query of GET /v1/items/{key}/events, as URL parameters. GET /v1/events/rows takes only after and limit.
//
//contract:event query item:ref=Key after:minimum=0 limit:minimum=1 limit:maximum=1000
type EventQuery struct {
	Item string
	// Also the rows where parentItem is the item.
	Tree bool
	// A seq: only rows after it.
	After int64
	// Only these kinds. A kind that ends with .* takes the whole domain (git.*).
	Kinds []string
	// At most 1000. Default 500.
	Limit int
}

// The answer of GET /v1/items/{key}/events. Rows in seq order.
//
//contract:event
type EventPage struct {
	Events []Record `json:"events"`
	// The after value of the next page.
	Next int64 `json:"next" contract:"minimum=0"`
	// The last seq of the daemon.
	Head int64 `json:"head" contract:"minimum=0"`
	More bool  `json:"more"`
}

// The body of POST /v1/events.
//
//contract:event
type EventAppend struct {
	Events []EventDraft `json:"events" contract:"maxItems=500"`
}

// The answer of POST /v1/events. accepted counts the new rows; a repeat id is not new.
//
//contract:event
type EventAppendResult struct {
	Accepted int   `json:"accepted" contract:"minimum=0"`
	Head     int64 `json:"head" contract:"minimum=0"`
}

// Any thing that an event or an AI task names.
//
// Go-only: Ref stays raw, because the runner only makes item subjects.
//
//contract:refs raw
//contract:raw {"oneOf":[{"$ref":"#/$defs/subject/project"},{"$ref":"#/$defs/subject/item"},{"$ref":"#/$defs/subject/repo"},{"$ref":"#/$defs/subject/change"},{"$ref":"#/$defs/subject/run"},{"$ref":"#/$defs/subject/job"},{"$ref":"#/$defs/subject/workspace"},{"$ref":"#/$defs/subject/session"}]}
type SubjectRef struct {
	Kind string          `json:"kind"`
	Ref  json.RawMessage `json:"ref"`
}

// Subject says what a row is about. An empty ID gets a new one.
type Subject struct {
	ID, Item, Parent, Project, Repo, Session, Summary string
	Provider, Corr, Machine                           string
	At                                                time.Time // zero: now
	Private                                           bool
	Copied                                            bool // a row of another home; the uplink does not send it
}

// Row is one row of the history. Actor.Machine is empty: Machine has it.
type Row struct {
	Seq                                                           int64
	ID                                                            string
	At, SeenAt                                                    time.Time
	Kind                                                          string
	Item, Parent, Project, Repo, Machine, Provider, Session, Corr string
	Actor                                                         Actor
	Summary                                                       string
	Payload                                                       json.RawMessage
	Private                                                       bool
	Trace, Cause                                                  string
	Depth                                                         int
}

// Link is the parent of an item. An empty parent: no parent now.
type Link struct{ Item, Parent string }

type (
	actorKey struct{}
	causeKey struct{}
)

type cause struct {
	id    string
	depth int
}

// WithActor sets the actor of the rows. The default is the daemon.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorKey{}, a)
}

// WithCause sets the row that causes the next rows, with its depth. An empty id removes it.
func WithCause(ctx context.Context, id string, depth int) context.Context {
	return context.WithValue(ctx, causeKey{}, cause{id, depth})
}

// Cause gives the row that WithCause set.
func Cause(ctx context.Context) (id string, depth int) {
	c, _ := ctx.Value(causeKey{}).(cause)
	return c.id, c.depth
}

// Emit writes one row in tx. A row with an id that exists is a no-op.
func Emit(tx *store.Tx, k Kind, s Subject) error {
	_, err := EmitNew(tx, k, s)
	return err
}

// EmitNew is Emit that gives the seq of the new row, or 0 when the id exists.
func EmitNew(tx *store.Tx, k Kind, s Subject) (seq int64, err error) {
	ctx := tx.Context()
	r, err := newRow(ctx, k, s)
	if err != nil {
		return 0, err
	}
	if r.Item != "" && r.Parent == "" {
		var parent sql.NullString
		err := tx.QueryRowContext(ctx, "SELECT parent FROM item_links WHERE item = ?", r.Item).Scan(&parent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("event: parent of %s: %w", r.Item, err)
		}
		r.Parent = parent.String
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO events (id, at, seen_at, kind, item, parent_item, project, repo, machine, provider,
		session, corr, actor_type, actor, on_behalf, via, summary, payload, private, trace, cause, depth, copied)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING RETURNING seq`,
		r.ID, r.At.UnixMilli(), r.SeenAt.UnixMilli(), r.Kind, null(r.Item), null(r.Parent), null(r.Project), null(r.Repo),
		null(r.Machine), null(r.Provider), null(r.Session), null(r.Corr), r.Actor.Type, r.Actor.Name, null(r.Actor.OnBehalf),
		r.Actor.Via, r.Summary, null(string(r.Payload)), r.Private, null(r.Trace), null(r.Cause), r.Depth, s.Copied).Scan(&seq)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("event: write %s: %w", r.ID, err)
	}
	tx.Touch(topic)
	return seq, nil
}

// EmitDraft writes a draft of Normalize in tx, with its actor, cause and trace. It gives the seq of the new row, or 0
// when the id exists. copied marks a row of another daemon.
func EmitDraft(tx *store.Tx, d Draft, copied bool) (seq int64, err error) {
	actor := Actor{Type: d.ActorType, Name: d.Actor, OnBehalf: d.OnBehalf, Via: d.Via}
	ctx := WithCause(WithActor(tx.Context(), actor), d.Cause, 0)
	if d.Trace != "" {
		ctx = obs.WithTrace(ctx, d.Trace)
	}
	return EmitNew(tx.With(ctx), draftKind{d.Kind, d.Payload}, Subject{ID: d.ID, At: d.At, Item: d.Item, Parent: d.ParentItem,
		Project: d.Project, Repo: d.Repo, Machine: d.Machine, Provider: d.Provider, Session: d.Session, Corr: d.Corr,
		Summary: d.Summary, Private: d.Private, Copied: copied})
}

// draftKind gives the kind and the payload of a draft to EmitNew.
type draftKind struct {
	kind    string
	payload json.RawMessage
}

func (k draftKind) Kind() string { return k.kind }

func (k draftKind) MarshalJSON() ([]byte, error) {
	if len(k.payload) == 0 {
		return []byte("null"), nil
	}
	return k.payload, nil
}

// newRow checks the subject and the context, and fits them to the limits.
func newRow(ctx context.Context, k Kind, s Subject) (Row, error) {
	now := time.Now()
	r := Row{ID: s.ID, At: s.At, SeenAt: now, Kind: k.Kind(), Item: UpperKey(s.Item), Parent: UpperKey(s.Parent),
		Project: s.Project, Repo: s.Repo, Machine: s.Machine, Provider: s.Provider, Session: s.Session, Corr: s.Corr,
		Summary: clip(s.Summary), Private: s.Private, Trace: obs.Trace(ctx)}
	if r.ID == "" {
		b := make([]byte, 16)
		rand.Read(b) // crypto/rand.Read never fails
		r.ID = "daemon:" + hex.EncodeToString(b)
	}
	if r.At.IsZero() {
		r.At = now
	}
	r.At = r.At.UTC().Truncate(time.Millisecond)
	if r.Item == r.Parent {
		r.Parent = ""
	}
	a, ok := ctx.Value(actorKey{}).(Actor)
	if !ok {
		a = Actor{Type: ActorSystem, Name: "oversire", Via: "daemon"}
	}
	r.Actor = a
	if r.Machine == "" {
		r.Machine = a.Machine
	}
	if id, depth := Cause(ctx); id != "" {
		if depth >= maxCauses {
			return r, fmt.Errorf("%w: %s after %s", ErrTooDeep, r.Kind, id)
		}
		r.Cause, r.Depth = id, depth+1
	}
	if err := r.check(); err != nil {
		return r, err
	}
	var err error
	r.Payload, err = payload(k)
	if err != nil {
		return r, fmt.Errorf("%w: %s: %w", ErrBadEvent, r.ID, err)
	}
	return r, nil
}

func (r Row) check() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrBadEvent}, args...)...)
	}
	switch t := r.Actor.Type; {
	case !idPattern.MatchString(r.ID):
		return bad("id %q is not <source>:<native id>", r.ID)
	case !kindPattern.MatchString(r.Kind):
		return bad("kind %q is not domain.verb", r.Kind)
	case t != ActorHuman && t != ActorAgent && t != ActorSystem && t != ActorProvider:
		return bad("%s: actor type %q", r.ID, t)
	case r.Actor.Name == "" || r.Actor.Via == "":
		return bad("%s: no actor or via", r.ID)
	}
	return nil
}

// payload marshals k. A payload over the limit becomes an empty object.
func payload(k Kind) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(k); err != nil {
		return nil, err
	}
	p := bytes.TrimSpace(b.Bytes())
	switch {
	case string(p) == "null":
		return nil, nil
	case p[0] != '{':
		return nil, errors.New("the payload is not an object")
	case len(p) > MaxPayload:
		return json.RawMessage(`{}`), nil
	}
	return p, nil
}

// Normalize checks a draft and fits it to the limits: the summary on one line of at most MaxSummary code points,
// and no payload over MaxPayload bytes. It does not check the kind against the catalog: the set is open.
func Normalize(d Draft) (Draft, error) {
	if err := d.check(); err != nil {
		return d, err
	}
	d.Item = UpperKey(d.Item)
	d.ParentItem = UpperKey(d.ParentItem)
	if d.Item == d.ParentItem {
		d.ParentItem = ""
	}
	d.Summary = clip(d.Summary)
	if len(d.Payload) > 0 {
		var b bytes.Buffer
		if json.Compact(&b, d.Payload) != nil || b.Len() == 0 || b.Bytes()[0] != '{' {
			return d, fmt.Errorf("%s: payload is not an object", d.ID)
		}
		d.Payload = b.Bytes()
		if len(d.Payload) > MaxPayload {
			d.Payload = json.RawMessage(`{}`)
		}
	}
	d.At = d.At.UTC().Truncate(time.Millisecond)
	return d, nil
}

// check refuses a draft that lacks a field of a row.
func (d Draft) check() error {
	switch {
	case !ValidID(d.ID):
		return fmt.Errorf("id %q is not <source>:<native id>", d.ID)
	case !kindPattern.MatchString(d.Kind):
		return fmt.Errorf("kind %q is not domain.verb", d.Kind)
	case d.At.IsZero():
		return fmt.Errorf("%s: no at", d.ID)
	case d.ActorType != ActorHuman && d.ActorType != ActorAgent && d.ActorType != ActorSystem && d.ActorType != ActorProvider:
		return fmt.Errorf("%s: actor type %q", d.ID, d.ActorType)
	case d.Actor == "" || d.Via == "":
		return fmt.Errorf("%s: no actor or via", d.ID)
	}
	return nil
}

// clip gives s on one line, with at most MaxSummary code points.
func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > MaxSummary {
		return string(r[:MaxSummary-1]) + "…"
	}
	return s
}

// ValidID tells if id has the form <source>:<native id>.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// UpperKey gives the item key in upper case, or "" when k is not a key.
func UpperKey(k string) string {
	k = strings.ToUpper(strings.TrimSpace(k))
	if !keyPattern.MatchString(k) {
		return ""
	}
	return k
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}
