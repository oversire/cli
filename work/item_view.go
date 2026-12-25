package work

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/action"
	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/store"
	"github.com/oversire/cli/wire"
)

const imagePath = "/v1/item-images/"

// pin is a favorite (the store collection pins).
type pin struct {
	ID      string          `json:"id"`
	Subject wire.SubjectRef `json:"subject"`
	At      time.Time       `json:"at"`
}

func (b *Board) pins() store.Collection[pin] {
	return store.NewCollection[pin](b.o.Store, "pins", b.o.Machine)
}

func pinID(key string) string { return "item:" + strings.ToUpper(key) }

// sinceOf reads a day as YYYY-MM-DD, or a time as RFC 3339.
func sinceOf(text string) (time.Time, error) {
	text = strings.TrimSpace(text)
	if t, err := time.ParseInLocation(time.DateOnly, text, time.Local); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, text)
}

// extras are the facts of a row that the loaded items do not hold.
type extras struct {
	favorites map[string]pin
	unread    map[string]bool   // keys with activity of another person that the user did not read
	epics     map[string]string // epic slot → short ID
}

func (r *Reads) extras(projects []Snap) (extras, error) {
	x := extras{epics: r.b.shortIDs()}
	var err error
	if x.favorites, err = r.b.pins().All(); err != nil {
		return x, err
	}
	x.unread, err = r.b.unreadKeys(projects)
	return x, err
}

// Unread gives the number of items with activity of another person that the user did not read.
func (b *Board) Unread() (int, error) {
	projects, err := b.Projects()
	if err != nil {
		return 0, err
	}
	keys, err := b.unreadKeys(projects)
	return len(keys), err
}

// unreadKeys gives the keys of the unread items of the projects.
func (b *Board) unreadKeys(projects []Snap) (map[string]bool, error) {
	out := map[string]bool{}
	all, err := b.o.Docs.Activity("", time.Time{})
	if err != nil {
		return out, err
	}
	marks, err := store.NewCollection[wire.ReadMark](b.o.Store, wire.CollectionReadMarks, b.o.Machine).All()
	if err != nil {
		return out, err
	}
	loaded := map[string]Snap{}
	for _, s := range projects {
		loaded[s.Summary.Ref.StoreKey()] = s
	}
	for _, e := range all[:min(len(all), activityRead)] {
		s := loaded[e.ProjectKey]
		item, ok := s.item(e.ItemID)
		if ok && !s.mine(e.Actor) && marks[strings.ToUpper(cmp.Or(e.ItemKey, item.Key))].ReadAt == nil {
			out[item.Key] = true
		}
	}
	return out, nil
}

// mine tells that a person is the user of the tracker.
func (s Snap) mine(who string) bool {
	return who != "" && (strings.EqualFold(who, s.Me) || strings.EqualFold(who, s.MeID))
}

func (x extras) row(s Snap, i provider.Item, below map[string]bool) wire.ItemRow {
	row := s.row(i)
	_, row.Favorite = x.favorites[pinID(i.Key)]
	row.Unread = x.unread[i.Key]
	if n := slices.IndexFunc(s.Epics, func(e provider.Epic) bool { return e.ID == i.EpicID }); n >= 0 {
		row.Epic = x.epics[epicSlot(s.Epics[n])]
	}
	for _, k := range s.Children(i.ID) {
		row.SubTotal++
		if s.finished(k, below) {
			row.SubDone++
		}
	}
	return row
}

// full adds the parts of the item page. A part that does not load stays empty and gets a note.
func (r *Reads) full(ctx context.Context, it Item, s Snap, comments []provider.Comment, out *wire.ItemView) error {
	x, err := r.extras([]Snap{s})
	if err != nil {
		return err
	}
	below := s.OpenBelow()
	view := x.row(s, it.Item, below)
	out.Favorite, out.Unread, out.Epic, out.SubDone, out.SubTotal = view.Favorite, view.Unread, view.Epic, view.SubDone, view.SubTotal
	areas, err := r.b.Areas()
	if err != nil {
		return err
	}
	out.Areas = areas[strings.ToUpper(it.Item.Key)]
	out.ParentInfo, out.Siblings = s.family(it.Item, below)
	out.EpicInfo = s.epicInfo(it.Item.EpicID, out.Epic)
	note := func(part string) { out.Notes = append(out.Notes, "The "+part+" did not load.") }

	ref := it.Ref()
	tracker, err := r.b.Tracker(ctx, it.Project.Summary.Ref.Account)
	if err != nil {
		note("links, attachments and relations")
		return nil
	}
	user := provider.WithUser(ctx)
	if lm, ok := tracker.(provider.LinkManager); ok {
		if out.Links, err = lm.Links(user, ref); err != nil {
			note("links")
		}
	}
	if reader, ok := tracker.(provider.AttachmentReader); ok {
		out.Attachments = attachments(user, reader, ref, note)
	}
	if ids := pictureIDs(tracker, it.Item.Body, comments); len(ids) > 0 {
		out.Images = map[string]string{}
		for _, id := range ids {
			out.Images[id] = imagePath + id + "?key=" + it.Item.Key
		}
	}
	if err := r.rel.Load(ctx, []string{it.Item.Key}); err != nil {
		note("relations")
	}
	list, loaded := r.rel.Of(it.Item.Key)
	if !loaded && !slices.Contains(out.Notes, "The relations did not load.") {
		note("relations")
	}
	finished := r.b.outside()
	for _, rel := range list {
		key := strings.ToUpper(rel.Item.Key)
		other, _ := r.b.Item(key)
		done, _ := finished(key)
		out.Relations = append(out.Relations, wire.ItemRelated{Kind: rel.Kind, Key: key, Title: other.Item.Title, Done: done})
	}
	return nil
}

// attachments reads the files of an item. note gets each part that did not load.
func attachments(ctx context.Context, reader provider.AttachmentReader, ref wire.ItemRef, note func(string)) (out []wire.ItemAttachment) {
	files, err := reader.Attachments(ctx, ref)
	if err != nil {
		note("attachments")
	}
	for _, f := range files {
		a := wire.ItemAttachment{ID: f.ID, Name: f.Name, Size: int64(f.Size), MimeType: f.MimeType, At: stamp(f.CreatedAt)}
		if a.URL, err = reader.AttachmentURL(ctx, ref, f); err != nil {
			note("link of " + f.Name)
		}
		out = append(out, a)
	}
	return out
}

// pictureIDs gives the ids of the pictures in the description and the comments.
func pictureIDs(tracker provider.Tracker, body string, comments []provider.Comment) []string {
	assets, ok := tracker.(provider.AssetResolver)
	if !ok {
		return nil
	}
	out := assets.AssetIDs(body)
	for _, c := range comments {
		out = append(out, assets.AssetIDs(c.Body)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// family gives the parent of an item and the sub-items of that parent. The item itself is one of them.
func (s Snap) family(i provider.Item, below map[string]bool) (*wire.ParentInfo, []wire.SubItemRow) {
	parent, ok := s.item(i.ParentID)
	if !ok {
		return nil, nil
	}
	o, _ := s.option(parent.StatusOptionID)
	info := &wire.ParentInfo{Key: parent.Key, Title: parent.Title, Status: o.Name, Closed: s.Closed(parent.StatusOptionID)}
	siblings := s.Children(parent.ID)
	for _, k := range siblings {
		info.Total++
		if s.finished(k, below) {
			info.Done++
		}
	}
	return info, s.subRows(siblings)
}

func (s Snap) epicInfo(id, shortID string) *wire.EpicInfo {
	n := slices.IndexFunc(s.Epics, func(e provider.Epic) bool { return e.ID == id })
	if n < 0 {
		return nil
	}
	e := s.Epics[n]
	r := s.rollup(e, 0)
	return &wire.EpicInfo{ID: e.ID, ShortID: shortID, Title: e.Title, Done: r.done, Total: r.total, TargetDate: stamp(e.TargetDate)}
}

// projectList gives the tracked projects with their counts.
func (r *Reads) projectList(_ context.Context, _ action.Call) (action.Answer, error) {
	projects, err := r.b.Projects()
	if err != nil {
		return action.Answer{}, err
	}
	out := wire.ProjectList{Projects: []wire.ProjectRow{}}
	for _, s := range projects {
		ref := s.Summary.Ref
		row := wire.ProjectRow{Identifier: s.Summary.Identifier, Name: s.Summary.Title, Account: ref.Account.ID, Vendor: ref.Account.Provider,
			URL: s.Summary.URL}
		for _, i := range s.Items {
			switch s.group(i.StatusOptionID) {
			case provider.StatusDone:
				continue
			case provider.StatusProgress, provider.StatusReview:
				row.InProgress++
			case provider.StatusBlocked:
				row.Blocked++
			}
			row.Open++
		}
		out.Projects = append(out.Projects, row)
	}
	return action.Answer{Summary: count(len(out.Projects), "project") + ".", Data: action.Clip(out, cliLimit)}, nil
}
