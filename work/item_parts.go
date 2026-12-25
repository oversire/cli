package work

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// ItemParts reads and changes the comments, files and links of an item, and archives, deletes and restores an item.
// It also finds an item that is not loaded by its key.
type ItemParts struct {
	b *Board
	x *Context // the sessions of an item
}

func NewItemParts(b *Board, x *Context) *ItemParts { return &ItemParts{b, x} }

// Actions gives the entries of the table.
func (p *ItemParts) Actions() []action.Spec {
	required := func(name, help string) action.Arg {
		return action.Arg{Name: name, Type: action.String, Help: help, Required: true}
	}
	key := required("key", "The item key, for example OVERSIRE-12.")
	comment := required("id", "The id of the comment, from item.comments.")
	spec := func(id, title, command, help string, kind action.Kind, run itemRun, args ...action.Arg) action.Spec {
		if kind != action.Read {
			run = p.b.whole("", run)
		}
		return action.Spec{ID: id, Title: title, Kind: kind, Command: command, Help: help, Args: args, Run: run}
	}
	return []action.Spec{
		spec("item.find", "Find an item", "item show", "Gives the key of a ticket from its address before a move.",
			action.Read, p.byAddress, required("ref", "The old address of the ticket.")),
		spec("item.attachments", "Files", "item attachment ls", "Lists the files of an item.", action.Read, p.files, key),
		spec("item.removeAttachment", "Delete a file", "item attachment rm", "Takes a file off an item.",
			action.Change, p.removeFile, key, required("id", "The id of the file, from item.attachments.")),
		spec("item.comments", "Comments", "item comments", "Lists the comments of an item, oldest first.", action.Read, p.comments, key),
		spec("item.editComment", "Edit a comment", "item comment edit", "Replaces the text of a comment.",
			action.Change, p.editComment, key, comment, required("body", "The Markdown comment.")),
		spec("item.deleteComment", "Delete a comment", "item comment rm", "Deletes a comment.", action.Change, p.deleteComment, key, comment),
		spec("item.links", "Links", "item links", "Lists the web links of an item.", action.Read, p.links, key),
		spec("item.removeLink", "Remove a link", "item unlink", "Removes a web link from an item.",
			action.Change, p.removeLink, key, required("url", "The URL of the link.")),
		spec("item.archive", "Archive item", "item archive", "Takes an item out of the lists, or brings it back. "+
			"An item with a live session stays.", action.Change, p.archive, key,
			action.Arg{Name: "on", Type: action.Bool, Help: "False brings the item back. Default true."}),
		spec("item.delete", "Delete item", "item delete", "Deletes an item. item.restore brings it back for 30 days. "+
			"An item with sub-items or with a live session stays.", action.Outward, p.delete, key),
		spec("item.restore", "Restore item", "item restore", "Brings back an item that was deleted in the last 30 days.",
			action.Change, p.restore, key),
	}
}

// find gives the item of the key: a loaded one, else one that the tracker of its project knows. With ok false the
// tracker has no item of the key, and it holds only the project and the key.
func (b *Board) find(ctx context.Context, key string) (it Item, ok bool, err error) {
	it, notLoaded := b.Item(key)
	if notLoaded == nil {
		return it, true, nil
	}
	key = strings.ToUpper(strings.TrimSpace(key))
	prefix, _, _ := strings.Cut(key, "-")
	s, err := b.Project(prefix)
	if err != nil {
		return Item{}, false, notLoaded
	}
	t, err := b.Tracker(ctx, s.Summary.Ref.Account)
	if err != nil {
		return Item{}, false, err
	}
	resolver, can := t.(provider.ItemKeyResolver)
	if !can {
		return Item{}, false, notLoaded
	}
	it = Item{Project: s.ProjectSnapshot, Item: provider.Item{Key: key}}
	ref, err := resolver.ItemByKey(ctx, key)
	if errors.Is(err, provider.ErrNotFound) {
		return it, false, nil
	}
	it.Item.ID, it.Item.Key, it.Item.URL = ref.ID, ref.Key, ref.URL
	return it, err == nil, err
}

// at decodes the args into in and gives the write of the item of the key.
func (p *ItemParts) at(ctx context.Context, c action.Call, in any, key *string) (*write, error) {
	if err := c.Decode(in); err != nil {
		return nil, err
	}
	it, ok, err := p.b.find(ctx, *key)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, action.NotAllowed("OverSire has no item %s.", *key)
	}
	return p.b.write(ctx, c.Who, it)
}

// idle refuses an item with a session that still runs.
func (p *ItemParts) idle(key string) error {
	for _, s := range p.x.o.Sessions(key) {
		if s.State != string(wire.PhaseDone) && s.State != string(wire.PhaseFailed) {
			return action.NotAllowed("%s has a live %s session on %s. End it first.", key, s.Agent, s.Machine)
		}
	}
	return nil
}

func (p *ItemParts) byAddress(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Ref string `json:"ref"`
	}
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	// Only the ticket store knows an address from before a move.
	t, err := p.b.Tracker(ctx, wire.AccountID{Provider: provider.BuiltinID, ID: provider.BuiltinAccount})
	if err != nil {
		return action.Answer{}, err
	}
	resolver, err := Need[provider.ItemKeyResolver](p.b, t, "old addresses")
	if err != nil {
		return action.Answer{}, err
	}
	ref, err := resolver.ItemByKey(ctx, in.Ref)
	if errors.Is(err, provider.ErrNotFound) {
		return action.Answer{}, action.NotAllowed("OverSire has no ticket with the address %s.", in.Ref)
	}
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: in.Ref + " is " + ref.Key + ".", Data: map[string]any{"key": ref.Key}}, nil
}

type keyArgs struct {
	Key string `json:"key"`
}

func (p *ItemParts) files(ctx context.Context, c action.Call) (action.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	reader, err := Need[provider.AttachmentReader](p.b, w.t, "attachments")
	if err != nil {
		return action.Answer{}, err
	}
	var notes []string
	out := attachments(provider.WithUser(ctx), reader, w.ref(), func(part string) { notes = append(notes, "The "+part+" did not load.") })
	if len(out) == 0 && len(notes) > 0 {
		return action.Answer{}, errors.New(notes[0])
	}
	return action.Answer{Summary: fmt.Sprintf("Files of %s: %d.", w.key(), len(out)),
		Data: append([]wire.ItemAttachment{}, out...)}, nil
}

func (p *ItemParts) removeFile(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
		ID  string `json:"id"`
	}
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	remover, err := Need[provider.AttachmentRemover](p.b, w.t, "delete of files")
	if err != nil {
		return action.Answer{}, err
	}
	if err := remover.RemoveAttachment(ctx, w.ref(), in.ID); err != nil {
		return action.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return action.Answer{Summary: "The file of " + w.key() + " is deleted."}, nil
}

func (p *ItemParts) comments(ctx context.Context, c action.Call) (action.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	list, err := w.t.Comments(provider.WithUser(ctx), w.ref())
	if err != nil {
		return action.Answer{}, err
	}
	slices.SortStableFunc(list, func(a, b provider.Comment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	out := []wire.ItemComment{}
	for _, x := range list {
		out = append(out, wire.ItemComment{ID: x.ID, Author: x.Author, Agent: x.Agent, At: stamp(x.CreatedAt), URL: x.URL, Body: x.Body})
	}
	return action.Answer{Summary: fmt.Sprintf("Comments of %s: %d.", w.key(), len(out)), Data: out}, nil
}

// commentEditor gives the write of a comment.
func (p *ItemParts) commentEditor(ctx context.Context, c action.Call, in any, key *string) (*write, provider.CommentEditor, error) {
	w, err := p.at(ctx, c, in, key)
	if err != nil {
		return nil, nil, err
	}
	editor, err := Need[provider.CommentEditor](p.b, w.t, "edit of comments")
	return w, editor, err
}

func (p *ItemParts) editComment(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key  string `json:"key"`
		ID   string `json:"id"`
		Body string `json:"body"`
	}
	w, editor, err := p.commentEditor(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if strings.TrimSpace(in.Body) == "" {
		return action.Answer{}, action.NotAllowed("The comment is empty.")
	}
	if err := editor.EditComment(ctx, w.ref(), in.ID, in.Body); err != nil {
		return action.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return action.Answer{Summary: "The comment of " + w.key() + " is edited."}, nil
}

func (p *ItemParts) deleteComment(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
		ID  string `json:"id"`
	}
	w, editor, err := p.commentEditor(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	if err := editor.DeleteComment(ctx, w.ref(), in.ID); err != nil {
		return action.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return action.Answer{Summary: "The comment of " + w.key() + " is deleted."}, nil
}

func (p *ItemParts) links(ctx context.Context, c action.Call) (action.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	links, err := Need[provider.LinkManager](p.b, w.t, "links")
	if err != nil {
		return action.Answer{}, err
	}
	list, err := links.Links(provider.WithUser(ctx), w.ref())
	if err != nil {
		return action.Answer{}, err
	}
	return action.Answer{Summary: fmt.Sprintf("Links of %s: %d.", w.key(), len(list)), Data: append([]string{}, list...)}, nil
}

func (p *ItemParts) removeLink(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
		URL string `json:"url"`
	}
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	remover, err := Need[provider.LinkRemover](p.b, w.t, "removal of links")
	if err != nil {
		return action.Answer{}, err
	}
	links, err := Need[provider.LinkManager](p.b, w.t, "links")
	if err != nil {
		return action.Answer{}, err
	}
	list, err := links.Links(ctx, w.ref())
	if err != nil {
		return action.Answer{}, err
	}
	if !slices.Contains(list, in.URL) {
		return action.Answer{}, action.NotAllowed("%s has no link %s.", w.key(), in.URL)
	}
	if err := remover.RemoveLink(ctx, w.ref(), in.URL); err != nil {
		return action.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return action.Answer{Summary: "Link removed from " + w.key() + "."}, nil
}

func (p *ItemParts) archive(ctx context.Context, c action.Call) (action.Answer, error) {
	var in struct {
		Key string `json:"key"`
		On  *bool  `json:"on"`
	}
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	on := in.On == nil || *in.On
	remover, err := Need[provider.ItemRemover](p.b, w.t, "archive")
	if err != nil {
		return action.Answer{}, err
	}
	if on {
		if err := p.idle(w.key()); err != nil {
			return action.Answer{}, err
		}
	}
	if err := remover.ArchiveItem(ctx, w.ref(), on); err != nil {
		return action.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	if on {
		return action.Answer{Summary: w.key() + " is archived."}, nil
	}
	return action.Answer{Summary: w.key() + " is back from the archive."}, nil
}

func (p *ItemParts) delete(ctx context.Context, c action.Call) (action.Answer, error) {
	var in keyArgs
	w, err := p.at(ctx, c, &in, &in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	remover, err := Need[provider.ItemRemover](p.b, w.t, "delete of items")
	if err != nil {
		return action.Answer{}, err
	}
	if err := p.idle(w.key()); err != nil {
		return action.Answer{}, err
	}
	if err := remover.DeleteItem(ctx, w.ref()); err != nil {
		return action.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return action.Answer{Summary: w.key() + " is deleted. Bring it back in 30 days: oversire item restore " + w.key() + "."}, nil
}

func (p *ItemParts) restore(ctx context.Context, c action.Call) (action.Answer, error) {
	var in keyArgs
	if err := c.Decode(&in); err != nil {
		return action.Answer{}, err
	}
	// A deleted item is not found. The tracker then restores it by its key.
	it, _, err := p.b.find(ctx, in.Key)
	if err != nil {
		return action.Answer{}, err
	}
	w, err := p.b.write(ctx, c.Who, it)
	if err != nil {
		return action.Answer{}, err
	}
	remover, err := Need[provider.ItemRemover](p.b, w.t, "restore of items")
	if err != nil {
		return action.Answer{}, err
	}
	if err := remover.RestoreItem(ctx, w.ref()); err != nil {
		return action.Answer{}, err
	}
	w.kept(ctx, "", nil, nil)
	return action.Answer{Summary: w.key() + " is restored."}, nil
}
