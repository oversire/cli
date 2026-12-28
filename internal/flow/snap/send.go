package snap

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"image/png"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/config"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/settings"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const sendWait = 45 * time.Second // the wait for a session to take the text

// sending is one send of a basket. No other send or edit holds the basket.
type sending struct {
	b   *Book
	who event.Actor
	r   record
}

// Send gives a basket to the target of req. A partial basket keeps its target, and a send uploads the files that it
// misses.
func (b *Book) Send(ctx context.Context, who event.Actor, id string, req SnapSend) (SnapSendResult, error) {
	var none SnapSendResult
	b.mu.Lock()
	r, err := b.claim(id)
	switch {
	case err != nil:
	case r.State == SnapSent:
		err = refuse(statusConflict, "This basket was sent.")
	case len(r.Shots) == 0:
		err = refuse(statusBadRequest, "The basket is empty.")
	default:
		b.busy[id] = true
	}
	b.mu.Unlock()
	if err != nil {
		return none, err
	}
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.busy, id)
	}()

	s := &sending{b, who, r}
	summary, err := s.run(ctx, req)
	if err != nil {
		return none, err
	}
	return SnapSendResult{Summary: summary, Basket: s.r.SnapBasket}, nil
}

func (s *sending) run(ctx context.Context, req SnapSend) (string, error) {
	if s.r.State == SnapPartial {
		return s.upload(ctx, "Uploaded the missing files to "+s.r.Key+".")
	}
	to := req.To
	if to == "" {
		if to = s.b.o.Settings.Now().Snap.SendMode; to != settings.SnapToIntake {
			to = settings.SnapToAgent
		}
	}
	switch to {
	case settings.SnapToIntake, settings.SnapToAgent:
		return s.intake(ctx, to)
	case settings.SnapToItem:
		return s.item(ctx, strings.TrimSpace(req.Key))
	case settings.SnapToSession:
		return s.session(ctx, strings.TrimSpace(req.Session))
	}
	return "", refuse(statusBadRequest, "Give to as intake, agent, item or session.")
}

// tracker gives the tracker of an account. It refuses one that cannot take the pictures.
func (s *sending) tracker(ctx context.Context, account vendors.AccountID) (source.Tracker, error) {
	t, err := s.b.o.Board.Tracker(ctx, account)
	if err != nil {
		return nil, err
	}
	if _, ok := t.(source.AttachmentUploader); !ok {
		return nil, refuse(statusConflict, "%s cannot take attachments.", s.b.o.Vendor(t.ID()))
	}
	return t, nil
}

// person refuses an agent: a session takes text only from a person.
func (s *sending) person() error {
	if s.who.Type == event.ActorAgent {
		return refuse(statusForbidden, "An agent cannot start a session or type into one.")
	}
	return nil
}

// intake makes an intake item with the pictures. For the agent target it then starts a session on the item. Each
// check comes before the item exists.
func (s *sending) intake(ctx context.Context, to settings.SnapTarget) (string, error) {
	if s.r.Project == "" {
		return "", refuse(statusBadRequest, "Pick a project first.")
	}
	p, err := s.b.o.Board.Project(s.r.Project)
	if err != nil {
		return "", err
	}
	t, err := s.tracker(ctx, p.Summary.Ref.Account)
	if err != nil {
		return "", err
	}
	if _, ok := t.(source.IntakeCreator); !ok || p.Intake == nil {
		return "", refuse(statusConflict, "Intake is off for %s.", s.r.Project)
	}
	text := ticket(s.r.SnapBasket)
	var start func(ctx context.Context, key, prompt string) error
	if to == settings.SnapToAgent {
		if err := s.person(); err != nil {
			return "", err
		}
		open, err := s.b.o.Desk.InCheckout(ctx, p.ProjectSnapshot, text.title())
		if err != nil {
			return "", err
		}
		start = func(ctx context.Context, key, prompt string) error {
			_, err := open(ctx, key, prompt)
			return err
		}
	}
	var made struct {
		Key, ID, URL string
		Intake       struct{ ID string }
	}
	if err := s.b.o.Acts.Invoke(ctx, s.who, "intake.create",
		map[string]any{"project": s.r.Project, "title": text.title(), "body": text.markdown()}, &made); err != nil {
		return "", err
	}
	s.r.To, s.r.Key, s.r.URL, s.r.ItemID, s.r.ItemProject = to, made.Key, made.URL, made.ID, s.r.Project
	summary, err := s.upload(ctx, "Made "+made.Key+" with "+shots(len(s.r.Shots))+".")
	if err != nil || start == nil {
		return summary, err
	}
	// The agent downloads the files into a folder of the home, or of its own machine when that is a different one.
	dir := s.b.path(s.r.ID, "download")
	if s.b.o.Desk.Machine() != s.b.o.Machine {
		dir = "~/oversire-snap/" + s.r.ID
	}
	prompt := strings.NewReplacer("{key}", made.Key, "{item}", made.ID, "{intake}", made.Intake.ID, "{project}", s.r.Project,
		"{workspace}", p.Summary.Ref.Account.ID, "{count}", strconv.Itoa(len(s.r.Shots)), "{dir}", dir).
		Replace(s.b.o.Settings.Now().Projects.Runtime.SnapPrompt)
	if err := start(ctx, made.Key, strings.ReplaceAll(prompt, "\n", " ")); err != nil {
		return summary + " The session did not start: " + err.Error(), nil
	}
	return summary + " A session started on it.", nil
}

// item adds the pictures and one comment with the notes to the item key.
func (s *sending) item(ctx context.Context, key string) (string, error) {
	if key == "" {
		return "", refuse(statusBadRequest, "Give the key of the item.")
	}
	it, err := s.b.o.Board.Item(key)
	if err != nil {
		return "", err
	}
	if _, err := s.tracker(ctx, it.Project.Summary.Ref.Account); err != nil {
		return "", err
	}
	if err := s.b.o.Acts.Invoke(ctx, s.who, "item.comment",
		map[string]any{"key": it.Item.Key, "body": ticket(s.r.SnapBasket).markdown()}, new(any)); err != nil {
		return "", err
	}
	s.r.To, s.r.Key, s.r.URL = settings.SnapToItem, it.Item.Key, it.Item.URL
	s.r.ItemID, s.r.ItemProject = it.Item.ID, it.Project.Summary.Identifier
	return s.upload(ctx, "Added "+shots(len(s.r.Shots))+" to "+it.Item.Key+".")
}

// files gives the pictures of the basket, one screenshot at a time.
func (s *sending) files(yield func(picture) error) error {
	for i, shot := range s.r.Shots {
		raw, err := os.ReadFile(s.b.path(s.r.ID, shot.ID+".png"))
		if err != nil {
			return err
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		all, err := pictures(i+1, img, shot)
		if err != nil {
			return err
		}
		for _, f := range all {
			if err := yield(f); err != nil {
				return err
			}
		}
	}
	return nil
}

// upload adds the files to the item of the basket. A basket that misses files stays partial, and a second send uploads
// only those. A partial basket with no list of missing files misses all of them.
func (s *sending) upload(ctx context.Context, summary string) (string, error) {
	// The item exists: keep the target now, so that a send that stops here makes no second item.
	if s.r.State == SnapOpen {
		s.r.State = SnapPartial
		if err := s.save(); err != nil {
			return "", err
		}
	}
	var missing []string
	var cause error
	err := s.files(func(f picture) error {
		if len(s.r.Missing) > 0 && !slices.Contains(s.r.Missing, f.name) {
			return nil
		}
		err := s.b.o.Acts.Invoke(ctx, s.who, "item.attach", map[string]any{"key": s.r.Key, "name": f.name, "data": f.data,
			"mimeType": "image/png", "project": s.r.ItemProject, "id": s.r.ItemID, "url": s.r.URL}, new(any))
		if err != nil {
			missing, cause = append(missing, f.name), cmp.Or(cause, err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(missing) > 0 {
		summary = fmt.Sprintf("%s is made, but %d files did not upload: %s. Send the basket again.", s.r.Key, len(missing), cause)
	}
	return summary, s.done(ctx, missing)
}

// session types the notes and the paths of the pictures into a session of this machine.
func (s *sending) session(ctx context.Context, id string) (string, error) {
	if err := s.person(); err != nil {
		return "", err
	}
	to, ok := s.b.o.Session(id)
	if !ok {
		return "", refuse(statusConflict, "Only a session on %s can take a basket.", s.b.o.Machine)
	}
	var paths []string
	err := s.files(func(f picture) error {
		path := s.b.path(s.r.ID, "send", f.name)
		paths = append(paths, path)
		return config.WriteFile(path, f.data, 0o600)
	})
	if err != nil {
		return "", err
	}
	// One line: a new line can submit the text early.
	text := strings.Join(strings.Fields(ticket(s.r.SnapBasket).markdown()), " ") + " Files: " + strings.Join(paths, " ")
	if _, err := s.b.o.Desk.Order(ctx, s.b.o.Machine, session.SendPayload{Session: to.Ref(), Text: text}, sendWait); err != nil {
		return "", err
	}
	s.r.To, s.r.Session = settings.SnapToSession, to.ID
	return "Sent " + shots(len(s.r.Shots)) + " to the session.", s.done(ctx, nil)
}

func (s *sending) save() error {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	return s.b.save(&s.r)
}

// done keeps where the basket went, and writes the row of the first send that ends.
func (s *sending) done(ctx context.Context, missing []string) error {
	first, now := s.r.SentAt == nil, s.b.o.Now().UTC().Truncate(time.Second)
	s.r.State, s.r.Missing, s.r.SentAt = SnapSent, missing, &now
	if len(missing) > 0 {
		s.r.State = SnapPartial
	}
	if err := s.save(); err != nil || !first {
		return err
	}
	target := map[settings.SnapTarget]string{settings.SnapToIntake: "a new ticket", settings.SnapToAgent: "a new ticket with an agent",
		settings.SnapToItem: s.r.Key, settings.SnapToSession: "a session"}[s.r.To]
	summary := "Sent " + shots(len(s.r.Shots))
	if s.r.Project != "" {
		summary += " of " + s.r.Project
	}
	s.b.row(ctx, s.who, s.r, KindSnapSent, "snap:"+s.r.ID+":sent", s.r.Key, summary+" to "+target,
		map[string]any{"target": s.r.To})
	return nil
}
