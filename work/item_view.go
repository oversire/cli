package work

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/source"
	twork "github.com/oversire/cli/internal/tracker/work"
)

const imagePath = "/v1/item-images/"

// pin is a favorite (the store collection pins).
type pin struct {
	ID      string           `json:"id"`
	Subject event.SubjectRef `json:"subject"`
	At      time.Time        `json:"at"`
}

func (b *Board) pins() fleet.Collection[pin] {
	return fleet.NewCollection[pin](b.o.Store, "pins", b.o.Machine)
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
	marks, err := fleet.NewCollection[twork.ReadMark](b.o.Store, twork.CollectionReadMarks, b.o.Machine).All()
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

func (x extras) row(s Snap, i source.Item, below map[string]bool) twork.ItemRow {
	row := s.Row(i)
	_, row.Favorite = x.favorites[pinID(i.Key)]
	row.Unread = x.unread[i.Key]
	if n := slices.IndexFunc(s.Epics, func(e source.Epic) bool { return e.ID == i.EpicID }); n >= 0 {
		row.Epic = x.epics[epicSlot(s.Epics[n])]
	}
	row.SubDone, row.SubTotal = s.SubProgress(i.ID, below)
	return row
}

// pageData is what the items of one full read share.
type pageData struct {
	x         extras
	areas     map[string][]string
	finished  func(key string) (done, known bool)
	below     map[string]map[string]bool // by store key
	relations error                      // the load of the relations
}

func (r *Reads) pageData(list []*reading, relations error) (*pageData, error) {
	p := &pageData{finished: r.b.Outside(), below: map[string]map[string]bool{}, relations: relations}
	var projects []Snap
	for _, x := range list {
		if key := x.s.Summary.Ref.StoreKey(); p.below[key] == nil {
			p.below[key], projects = x.s.OpenBelow(), append(projects, x.s)
		}
	}
	var err error
	if p.x, err = r.extras(projects); err != nil {
		return nil, err
	}
	p.areas, err = r.b.Areas()
	return p, err
}

// full adds the parts of the item page. A part that did not load stays empty and gets a note.
func (r *Reads) full(x *reading, p *pageData, out *twork.ItemView) {
	it, s := x.it, x.s
	below := p.below[s.Summary.Ref.StoreKey()]
	view := p.x.row(s, it.Item, below)
	out.Favorite, out.Unread, out.Epic, out.SubDone, out.SubTotal = view.Favorite, view.Unread, view.Epic, view.SubDone, view.SubTotal
	out.Areas = p.areas[strings.ToUpper(it.Item.Key)]
	out.ParentInfo, out.Siblings = s.family(it.Item, below)
	out.EpicInfo = s.epicInfo(it.Item.EpicID, out.Epic)
	out.Links, out.Attachments, out.Notes = x.links, x.files, x.notes
	if x.tracker == nil {
		return
	}
	if len(x.pictures) > 0 {
		out.Images = map[string]string{}
		for _, id := range x.pictures {
			out.Images[id] = imagePath + id + "?key=" + it.Item.Key
		}
	}
	// The relations of a deleted ticket do not load.
	if !it.Item.DeletedAt.IsZero() {
		return
	}
	list, loaded := r.rel.Of(it.Item.Key)
	if p.relations != nil || !loaded {
		out.Notes = append(out.Notes, "The relations did not load.")
	}
	titles, err := r.b.Titles(list)
	if err != nil {
		out.Notes = append(out.Notes, "The titles of the relations did not load.")
	}
	for _, rel := range list {
		key := strings.ToUpper(rel.Item.Key)
		done, _ := p.finished(key)
		out.Relations = append(out.Relations, twork.ItemRelated{Kind: rel.Kind, Key: key, Title: titles[key], Done: done})
	}
}

// Titles gives the title of the other item of each relation by upper-case key. Those of built-in items that are not
// loaded come from the ticket store in one read.
func (b *Board) Titles(list []source.ItemRelation) (map[string]string, error) {
	loaded, err := b.items()
	if err != nil {
		return nil, err
	}
	out, ids := map[string]string{}, []string{}
	for _, r := range list {
		key := strings.ToUpper(r.Item.Key)
		if it, ok := loaded[key]; ok {
			out[key] = it.Item.Title
		} else if builtin(r.Item.Project.Account) {
			ids = append(ids, r.Item.ID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	t, err := b.ticketStore()
	if err != nil {
		return out, err
	}
	items, err := t.ItemsByID(b.o.Base, ids)
	for _, i := range items {
		out[strings.ToUpper(i.Key)] = i.Title
	}
	return out, err
}

// attachments reads the files of an item. note gets each part that did not load.
func attachments(ctx context.Context, reader source.AttachmentReader, ref session.ItemRef, note func(string)) []twork.ItemAttachment {
	files, err := reader.Attachments(ctx, ref)
	if err != nil {
		note("attachments")
	}
	return fileRows(ctx, reader, ref, files, note)
}

// fileRows gives the files with their links. note gets each link that did not load.
func fileRows(ctx context.Context, reader source.AttachmentReader, ref session.ItemRef, files []source.Attachment,
	note func(string)) (out []twork.ItemAttachment) {
	for _, f := range files {
		a := twork.ItemAttachment{ID: f.ID, Name: f.Name, Size: int64(f.Size), MimeType: f.MimeType, At: Stamp(f.CreatedAt), URL: f.URL}
		if a.URL == "" {
			var err error
			if a.URL, err = reader.AttachmentURL(ctx, ref, f); err != nil {
				note("link of " + f.Name)
			}
		}
		out = append(out, a)
	}
	return out
}

// pictureIDs gives the ids of the pictures in the description and the comments.
func pictureIDs(tracker source.Tracker, body string, comments []source.Comment) []string {
	assets, ok := tracker.(source.AssetResolver)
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
func (s Snap) family(i source.Item, below map[string]bool) (*twork.ParentInfo, []twork.SubItemRow) {
	parent, ok := s.item(i.ParentID)
	if !ok {
		return nil, nil
	}
	o, _ := s.Option(parent.StatusOptionID)
	info := &twork.ParentInfo{Key: parent.Key, Title: parent.Title, Status: o.Name, Closed: s.Closed(parent.StatusOptionID)}
	siblings := s.Children(parent.ID)
	for _, k := range siblings {
		info.Total++
		if s.Finished(k, below) {
			info.Done++
		}
	}
	return info, s.SubRows(siblings)
}

func (s Snap) epicInfo(id, shortID string) *twork.EpicInfo {
	n := slices.IndexFunc(s.Epics, func(e source.Epic) bool { return e.ID == id })
	if n < 0 {
		return nil
	}
	e := s.Epics[n]
	r := s.rollup(e, 0)
	return &twork.EpicInfo{ID: e.ID, ShortID: shortID, Title: e.Title, Done: r.done, Total: r.total, TargetDate: Stamp(e.TargetDate)}
}

// projectList gives the tracked projects with their counts.
func (r *Reads) projectList(_ context.Context, _ app.Call) (app.Answer, error) {
	projects, err := r.b.Projects()
	if err != nil {
		return app.Answer{}, err
	}
	out := twork.ProjectList{Projects: []twork.ProjectRow{}}
	for _, s := range projects {
		ref := s.Summary.Ref
		row := twork.ProjectRow{Identifier: s.Summary.Identifier, Name: s.Summary.Title, Account: ref.Account.ID, Vendor: ref.Account.Provider,
			URL: s.Summary.URL}
		for _, i := range s.Items {
			switch s.Group(i.StatusOptionID) {
			case source.StatusDone:
				continue
			case source.StatusProgress, source.StatusReview:
				row.InProgress++
			case source.StatusBlocked:
				row.Blocked++
			}
			row.Open++
		}
		out.Projects = append(out.Projects, row)
	}
	return app.Answer{Summary: count(len(out.Projects), "project") + ".", Data: app.ClipData(out, cliLimit)}, nil
}
