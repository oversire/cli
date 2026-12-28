package work

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

// SessionFact is one agent session of an item. Local: it runs on this machine.
type SessionFact struct {
	Machine   string `json:"machine"`
	Local     bool   `json:"local"`
	Agent     string `json:"agent"`
	State     string `json:"state"`
	Since     string `json:"since"`
	Repo      string `json:"repo,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Message   string `json:"message,omitempty"`
}

// ItemParts reads and changes the comments, files and links of an item, and archives, deletes and restores an item.
// A tracker ref is enough for it, so it also acts on an item that is not loaded.
type ItemParts struct {
	b        *Board
	sessions func(key string) []SessionFact // of an item
}

func NewItemParts(b *Board, sessions func(key string) []SessionFact) *ItemParts {
	return &ItemParts{b, sessions}
}

// Actions gives the entries of the table.
func (p *ItemParts) Actions() []app.Action {
	required := func(name, help string) app.ActionArg {
		return app.ActionArg{Name: name, Type: app.ArgString, Help: help, Required: true}
	}
	key := required("key", "The item key, for example OVERSIRE-12.")
	comment := required("id", "The id of the comment, from item.comments.")
	spec := func(id, title, command, help string, kind app.ActionKind, run itemRun, args ...app.ActionArg) app.Action {
		if kind != app.ActionRead {
			run = p.b.whole("", run)
		}
		return app.Action{ID: id, Title: title, Kind: kind, Command: command, Help: help, Args: args, Run: run}
	}
	return []app.Action{
		spec("item.find", "Find an item", "item show", "Gives the key of a ticket from its address before a move.",
			app.ActionRead, p.byAddress, required("ref", "The old address of the ticket.")),
		spec("item.attachments", "Files", "item attachment ls", "Lists the files of an item.", app.ActionRead, p.files, key),
		spec("item.removeAttachment", "Delete a file", "item attachment rm", "Takes a file off an item.",
			app.ActionChange, p.removeFile, key, required("id", "The id of the file, from item.attachments.")),
		spec("item.comments", "Comments", "item comments", "Lists the comments of an item, oldest first.", app.ActionRead, p.comments, key),
		spec("item.editComment", "Edit a comment", "item comment edit", "Replaces the text of a comment.",
			app.ActionChange, p.editComment, key, comment, required("body", "The Markdown comment.")),
		spec("item.deleteComment", "Delete a comment", "item comment rm", "Deletes a comment.", app.ActionChange, p.deleteComment, key, comment),
		spec("item.links", "Links", "item links", "Lists the web links of an item.", app.ActionRead, p.links, key),
		spec("item.removeLink", "Remove a link", "item unlink", "Removes a web link from an item.",
			app.ActionChange, p.removeLink, key, required("url", "The URL of the link.")),
		spec("item.archive", "Archive item", "item archive", "Takes an item out of the lists, or brings it back. "+
			"An item with a live session stays.", app.ActionChange, p.archive, key,
			app.ActionArg{Name: "on", Type: app.ArgBool, Help: "False brings the item back. Default true."}),
		spec("item.delete", "Delete item", "item delete", "Deletes an item. item.restore brings it back for 30 days. "+
			"An item with sub-items or with a live session stays.", app.ActionOutward, p.delete, key),
		spec("item.restore", "Restore item", "item restore", "Brings back an item that was deleted in the last 30 days.",
			app.ActionChange, p.restore, key),
	}
}

// at decodes the args into in and gives the write of the item of the key.
func (p *ItemParts) at(ctx context.Context, c app.Call, in any, key *string) (*write, error) {
	if err := c.Decode(in); err != nil {
		return nil, err
	}
	it, ok, err := p.b.find(ctx, *key)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, app.NotAllowed("OverSire has no item %s.", *key)
	}
	return p.b.write(ctx, c.Who, it)
}

// idle refuses an item with a session that still runs.
func (p *ItemParts) idle(key string) error {
	for _, s := range p.sessions(key) {
		if s.State != string(session.PhaseDone) && s.State != string(session.PhaseFailed) {
			return app.NotAllowed("%s has a live %s session on %s. End it first.", key, s.Agent, s.Machine)
		}
	}
	return nil
}

func (p *ItemParts) byAddress(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Ref string `json:"ref"`
	}
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	// Only the ticket store knows an address from before a move.
	t, err := p.b.Tracker(ctx, vendors.AccountID{Provider: vendors.BuiltinID, ID: vendors.BuiltinAccount})
	if err != nil {
		return app.Answer{}, err
	}
	resolver, err := Need[source.ItemKeyResolver](p.b, t, "old addresses")
	if err != nil {
		return app.Answer{}, err
	}
	ref, err := resolver.ItemByKey(ctx, in.Ref)
	if errors.Is(err, vendors.ErrNotFound) {
		return app.Answer{}, app.NotAllowed("OverSire has no ticket with the address %s.", in.Ref)
	}
	if err != nil {
		return app.Answer{}, err
	}
	return app.Answer{Summary: in.Ref + " is " + ref.Key + ".", Data: map[string]any{"key": ref.Key}}, nil
}

type keyArgs struct {
	Key string `json:"key"`
}

func (p *ItemParts) files(ctx context.Context, c app.Call) (app.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	reader, err := Need[source.AttachmentReader](p.b, w.t, "attachments")
	if err != nil {
		return app.Answer{}, err
	}
	var notes []string
	ctx, cancel := p.b.limited(vendors.WithUser(ctx), w.project().Account)
	defer cancel()
	out := attachments(ctx, reader, w.ref(), func(part string) { notes = append(notes, "The "+part+" did not load.") })
	_, out = p.b.unsentParts(w.item, nil, out)
	if len(out) == 0 && len(notes) > 0 {
		return app.Answer{}, errors.New(notes[0])
	}
	summary := fmt.Sprintf("Files of %s: %d.", w.key(), len(out))
	if slices.Contains(notes, "The attachments did not load.") {
		summary += " " + notes[0]
	}
	return app.Answer{Summary: summary, Data: append([]ItemAttachment{}, out...)}, nil
}

func (p *ItemParts) removeFile(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key string `json:"key"`
		ID  string `json:"id"`
	}
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	remover, err := Need[source.AttachmentRemover](p.b, w.t, "delete of files")
	if err != nil {
		return app.Answer{}, err
	}
	if err := remover.RemoveAttachment(ctx, w.ref(), in.ID); err != nil {
		return app.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return app.Answer{Summary: "The file of " + w.key() + " is deleted."}, nil
}

func (p *ItemParts) comments(ctx context.Context, c app.Call) (app.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	list, err := w.t.Comments(vendors.WithUser(ctx), w.ref())
	if err != nil {
		return app.Answer{}, err
	}
	slices.SortStableFunc(list, func(a, b source.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out := []ItemComment{}
	for _, x := range list {
		out = append(out, commentRow(x))
	}
	return app.Answer{Summary: fmt.Sprintf("Comments of %s: %d.", w.key(), len(out)), Data: out}, nil
}

// commentEditor gives the write of a comment.
func (p *ItemParts) commentEditor(ctx context.Context, c app.Call, in any, key *string) (*write, source.CommentEditor, error) {
	w, err := p.at(ctx, c, in, key)
	if err != nil {
		return nil, nil, err
	}
	editor, err := Need[source.CommentEditor](p.b, w.t, "edit of comments")
	return w, editor, err
}

func (p *ItemParts) editComment(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key  string `json:"key"`
		ID   string `json:"id"`
		Body string `json:"body"`
	}
	w, editor, err := p.commentEditor(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	if strings.TrimSpace(in.Body) == "" {
		return app.Answer{}, app.NotAllowed("The comment is empty.")
	}
	if err := editor.EditComment(ctx, w.ref(), in.ID, in.Body); err != nil {
		return app.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return app.Answer{Summary: "The comment of " + w.key() + " is edited."}, nil
}

func (p *ItemParts) deleteComment(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key string `json:"key"`
		ID  string `json:"id"`
	}
	w, editor, err := p.commentEditor(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	if err := editor.DeleteComment(ctx, w.ref(), in.ID); err != nil {
		return app.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return app.Answer{Summary: "The comment of " + w.key() + " is deleted."}, nil
}

func (p *ItemParts) links(ctx context.Context, c app.Call) (app.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	links, err := Need[source.LinkManager](p.b, w.t, "links")
	if err != nil {
		return app.Answer{}, err
	}
	ctx, cancel := p.b.limited(vendors.WithUser(ctx), w.project().Account)
	defer cancel()
	list, err := links.Links(ctx, w.ref())
	list, _ = p.b.unsentParts(w.item, list, nil)
	summary := fmt.Sprintf("Links of %s: %d.", w.key(), len(list))
	switch {
	case err == nil:
	case vendors.NoAnswer(err) && len(list) > 0:
		summary = p.b.o.Vendors.Name(w.t.ID()) + " did not answer: the list has only the links that it does not have yet."
	default:
		return app.Answer{}, err
	}
	return app.Answer{Summary: summary, Data: append([]string{}, list...)}, nil
}

func (p *ItemParts) removeLink(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key string `json:"key"`
		URL string `json:"url"`
	}
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	remover, err := Need[source.LinkRemover](p.b, w.t, "removal of links")
	if err != nil {
		return app.Answer{}, err
	}
	links, err := Need[source.LinkManager](p.b, w.t, "links")
	if err != nil {
		return app.Answer{}, err
	}
	list, err := links.Links(ctx, w.ref())
	if err != nil {
		return app.Answer{}, err
	}
	if !slices.Contains(list, in.URL) {
		return app.Answer{}, app.NotAllowed("%s has no link %s.", w.key(), in.URL)
	}
	if err := remover.RemoveLink(ctx, w.ref(), in.URL); err != nil {
		return app.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return app.Answer{Summary: "Link removed from " + w.key() + "."}, nil
}

func (p *ItemParts) archive(ctx context.Context, c app.Call) (app.Answer, error) {
	var in struct {
		Key string `json:"key"`
		On  *bool  `json:"on"`
	}
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	on := in.On == nil || *in.On
	remover, err := Need[source.ItemRemover](p.b, w.t, "archive")
	if err != nil {
		return app.Answer{}, err
	}
	if on {
		if err := p.idle(w.key()); err != nil {
			return app.Answer{}, err
		}
	}
	if err := remover.ArchiveItem(ctx, w.ref(), on); err != nil {
		return app.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	if on {
		return app.Answer{Summary: w.key() + " is archived."}, nil
	}
	return app.Answer{Summary: w.key() + " is back from the archive."}, nil
}

func (p *ItemParts) delete(ctx context.Context, c app.Call) (app.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	remover, err := Need[source.ItemRemover](p.b, w.t, "delete of items")
	if err != nil {
		return app.Answer{}, err
	}
	if err := p.idle(w.key()); err != nil {
		return app.Answer{}, err
	}
	if err := remover.DeleteItem(ctx, w.ref()); err != nil {
		return app.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return app.Answer{Summary: w.key() + " is deleted. Bring it back in 30 days: oversire item restore " + w.key() + "."}, nil
}

func (p *ItemParts) restore(ctx context.Context, c app.Call) (app.Answer, error) {
	var in keyArgs
	if err := c.Decode(&in); err != nil {
		return app.Answer{}, err
	}
	// A deleted item is not found. The tracker then restores it by its key.
	it, _, err := p.b.find(ctx, in.Key)
	if err != nil {
		return app.Answer{}, err
	}
	w, err := p.b.write(ctx, c.Who, it)
	if err != nil {
		return app.Answer{}, err
	}
	remover, err := Need[source.ItemRemover](p.b, w.t, "restore of items")
	if err != nil {
		return app.Answer{}, err
	}
	if err := remover.RestoreItem(ctx, w.ref()); err != nil {
		return app.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return app.Answer{Summary: w.key() + " is restored."}, nil
}
