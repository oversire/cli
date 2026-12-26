package plane

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

const (
	statusAge  = 10 * time.Minute // also the Modules switch
	membersAge = time.Hour
	indexAge   = 10 * time.Second
	modulesAge = time.Minute // the module list, only for the order of modules
	fullEvery  = 10 * time.Minute
	missAge    = time.Hour
	defColor   = "#9CA3AF"
)

// limits are the gate rules of Plane. It allows 60 requests a minute.
var limits = vendors.Limits{ //nolint:gochecknoglobals // a fixed table that no code changes
	PerMinute: 40, Burst: 40, Concurrent: 2, Reserved: 1,
	MaxWait: time.Minute, FirstBlock: 15 * time.Second, MaxBlock: time.Minute, Quiet: 10 * time.Minute,
}

type tracker struct {
	api     api
	env     Env
	account vendors.AccountID

	mu       sync.Mutex // for all fields below
	me       *vendors.Identity
	people   *people
	peopleAt time.Time
	listed   bool // projects holds each project of the workspace
	projects map[string]*project
	refs     map[string]vendors.ItemRef // item id → ref, for relations and keys
	misses   map[string]time.Time       // item id → the last lookup that asked all projects
}

// project is what the tracker keeps of one project.
type project struct {
	identifier string
	statuses   cached[[]source.StatusOption]
	modulesOn  cached[bool]
	modules    cached[[]source.Epic]
	index      cached[[]source.ItemStub] // a zero time: no index yet
	members    map[string][]string       // item id → its modules, the epic first; nil: no good read
	items      map[string]source.Item
	writes     int  // counts the writes, so that an index read that began before one is not kept
	stale      bool // a write made the index old
	fullAt     time.Time
	pending    map[string]bool // work item ids that are pending in the intake
}

type cached[T any] struct {
	value T
	at    time.Time
}

type people struct {
	list  []vendors.PersonDetail
	names map[string]string // with the bots
}

func newTracker(a vendors.Account, env Env) (*tracker, error) {
	workspace := cmp.Or(a.Values["workspace"], a.ID.ID)
	if workspace == "" {
		return nil, errors.New("The Plane account has no workspace.") //nolint:staticcheck // a person reads the text
	}
	host := strings.TrimRight(cmp.Or(a.Values["host"], cloudHost), "/")
	if u, err := url.Parse(host); err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("The Plane host %q is not an http or https address.", host) //nolint:staticcheck // a person reads the text
	}
	web := host
	if host == cloudHost {
		web = "https://app.plane.so"
	}
	account := vendors.AccountID{Provider: id, ID: workspace}
	gate := env.Gates.Get(id+":"+workspace, limits)
	return &tracker{
		api: api{host: host, web: web, workspace: workspace, token: a.Token, log: env.Log,
			http: gatedHTTP{gate, timeout{env.HTTP}}, plain: env.HTTP},
		env: env, account: account,
		projects: map[string]*project{}, refs: map[string]vendors.ItemRef{}, misses: map[string]time.Time{},
	}, nil
}

func (t *tracker) ID() string                 { return id }
func (t *tracker) Account() vendors.AccountID { return t.account }

func (t *tracker) Flags() []vendors.Capability {
	return []vendors.Capability{source.CapPriority, source.CapSubItems, source.CapDates}
}

func (t *tracker) PollPolicy() vendors.PollPolicy {
	return vendors.PollPolicy{MinInterval: time.Minute, RequestsPerHour: 3600}
}

// with reads or changes the data of one project under the lock.
func (t *tracker) with(projectID string, f func(*project)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.projects[projectID]
	if p == nil {
		p = &project{}
		t.projects[projectID] = p
	}
	f(p)
}

// dropIndex follows each write, also a failed one: Plane can have the change with no answer.
func (t *tracker) dropIndex(projectID string) {
	t.with(projectID, func(s *project) { s.writes, s.stale = s.writes+1, true })
}

func (t *tracker) post(ctx context.Context, path string, body, out any) error {
	return t.api.send(ctx, http.MethodPost, path, nil, body, out)
}

func (t *tracker) patch(ctx context.Context, path string, body any) error {
	return t.api.send(ctx, http.MethodPatch, path, nil, body, nil)
}

func (t *tracker) delete(ctx context.Context, path string) error {
	return t.api.send(ctx, http.MethodDelete, path, nil, nil, nil)
}

func (t *tracker) fresh(at time.Time, age time.Duration) bool {
	return !at.IsZero() && t.env.Now().Sub(at) < age
}

// stops tells that a read cannot go on: a rate limit or the end of ctx.
func stops(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, vendors.ErrRateLimited)
}

// gone tells that Plane has no page for the item.
func gone(err error) bool {
	return errors.Is(err, vendors.ErrNotFound) || vendors.Code(err) == vendors.CodePendingIntake
}

func (t *tracker) get(ctx context.Context, path string, query url.Values, out any) error {
	return t.api.send(ctx, http.MethodGet, path, query, nil, out)
}

func (t *tracker) Probe(ctx context.Context) (vendors.Identity, error) {
	t.mu.Lock()
	me := t.me
	t.mu.Unlock()
	if me != nil {
		return *me, nil
	}
	var u userRow
	if err := t.get(ctx, "/api/v1/users/me/", nil, &u); err != nil {
		return vendors.Identity{}, err
	}
	if u.ID == "" {
		return vendors.Identity{}, vendors.Decoding("Plane gave no user")
	}
	me = &vendors.Identity{Person: vendors.PersonRef{ID: string(u.ID), Name: u.name(), Login: u.DisplayName}}
	t.mu.Lock()
	t.me = me
	t.mu.Unlock()
	return *me, nil
}

type userRow struct {
	ID          ref    `json:"id"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	IsBot       bool   `json:"is_bot"`
}

func (u userRow) name() string { return cmp.Or(u.DisplayName, u.Email, string(u.ID)) }

// memberRow is a user, or a membership with the user below member.
type memberRow struct {
	userRow
	Member   json.RawMessage `json:"member"`
	Role     int             `json:"role"`
	RoleSlug string          `json:"role_slug"`
}

func (m memberRow) user() userRow {
	var u userRow
	if json.Unmarshal(m.Member, &u) == nil && u.ID != "" {
		return u
	}
	return m.userRow
}

// directory gives the people of the workspace. With no names yet, a 403 or 404 gives an empty directory.
func (t *tracker) directory(ctx context.Context) (people, error) {
	t.mu.Lock()
	old, at := t.people, t.peopleAt
	t.mu.Unlock()
	if old != nil && t.fresh(at, membersAge) {
		return *old, nil
	}
	found, err := t.readPeople(ctx)
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return people{}, err
		case old != nil:
			return *old, nil
		case errors.Is(err, vendors.ErrForbidden), errors.Is(err, vendors.ErrNotFound):
			return people{}, nil
		}
		return people{}, err
	}
	t.mu.Lock()
	t.people, t.peopleAt = &found, t.env.Now()
	t.mu.Unlock()
	return found, nil
}

func (t *tracker) readPeople(ctx context.Context) (people, error) {
	p, err := t.api.page(ctx, t.api.v1()+"/members/", nil)
	if err != nil {
		return people{}, err
	}
	out := people{list: []vendors.PersonDetail{}, names: map[string]string{}}
	for _, data := range p.Results {
		var m memberRow
		if json.Unmarshal(data, &m) != nil {
			return people{}, vendors.Decoding("a Plane member has a wrong type")
		}
		u := m.user()
		if u.ID == "" {
			continue
		}
		out.names[string(u.ID)] = u.name()
		if !u.IsBot {
			out.list = append(out.list, vendors.PersonDetail{ID: string(u.ID), Name: u.name(), Login: u.DisplayName,
				Email: u.Email, Sources: []string{id + ":" + t.account.ID}})
		}
	}
	return out, nil
}

func (t *tracker) Members(ctx context.Context) ([]vendors.PersonDetail, error) {
	d, err := t.directory(ctx)
	return slices.Clone(d.list), err
}

type projectRow struct {
	ID              ref             `json:"id"`
	Name            *string         `json:"name"`
	Identifier      string          `json:"identifier"`
	ArchivedAt      string          `json:"archived_at"`
	LogoProps       json.RawMessage `json:"logo_props"`
	ModuleView      *bool           `json:"module_view"`
	CycleView       bool            `json:"cycle_view"`
	IntakeView      bool            `json:"intake_view"`
	PageView        bool            `json:"page_view"`
	TimeTracking    bool            `json:"is_time_tracking_enabled"`
	Estimate        ref             `json:"estimate"`
	Network         *int            `json:"network"`
	Description     string          `json:"description"`
	DescriptionHTML string          `json:"description_html"`
	Lead            ref             `json:"project_lead"`
	DefaultAssignee ref             `json:"default_assignee"`
}

// logo reads logo_props. Plane gives an emoji as decimal code points with "-" between them.
func (p projectRow) logo() *source.ProjectLogo {
	var props struct {
		InUse string `json:"in_use"`
		Emoji struct {
			Value string `json:"value"`
		} `json:"emoji"`
		Icon struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"icon"`
	}
	if json.Unmarshal(p.LogoProps, &props) != nil {
		return nil // only the look of the project is lost
	}
	switch props.InUse {
	case "emoji":
		var value []rune
		for part := range strings.SplitSeq(props.Emoji.Value, "-") {
			if n, err := strconv.ParseInt(part, 10, 32); err == nil && n > 0 {
				value = append(value, rune(n))
			}
		}
		if len(value) > 0 {
			return &source.ProjectLogo{Kind: "emoji", Value: string(value)}
		}
	case "icon":
		if props.Icon.Name != "" {
			return &source.ProjectLogo{Kind: "icon", Value: props.Icon.Name, Color: props.Icon.Color}
		}
	}
	return nil
}

func (t *tracker) projectPath(p vendors.ProjectRef) string {
	return t.api.v1() + "/projects/" + p.ID + "/"
}

func (t *tracker) projectRow(ctx context.Context, p vendors.ProjectRef) (projectRow, error) {
	var out projectRow
	if err := t.get(ctx, t.projectPath(p), nil, &out); err != nil {
		return projectRow{}, err
	}
	if out.ID == "" {
		return projectRow{}, vendors.Decoding("Plane gave no project")
	}
	t.with(p.ID, func(s *project) { s.identifier = out.Identifier })
	return out, nil
}

func (t *tracker) Projects(ctx context.Context) ([]source.Project, error) {
	list, err := t.api.list(ctx, t.api.v1()+"/projects/", nil, 1000, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[projectRow](list)
	if err != nil {
		return nil, err
	}
	out := []source.Project{}
	for _, r := range found {
		if r.Name == nil {
			continue
		}
		pid := string(r.ID)
		t.with(pid, func(s *project) { s.identifier = r.Identifier })
		out = append(out, source.Project{
			Ref:        vendors.ProjectRef{Account: t.account, ID: pid, Key: r.Identifier},
			Identifier: r.Identifier, Title: *r.Name, URL: t.api.projectWeb(pid) + "/issues/",
			Closed: r.ArchivedAt != "", Logo: r.logo(),
		})
	}
	t.mu.Lock()
	t.listed = true
	t.mu.Unlock()
	slices.SortStableFunc(out, func(a, b source.Project) int { return compareFold(a.Title, b.Title) })
	return out, nil
}

func compareFold(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) }

// identifier is the "ENG" of a key.
func (t *tracker) identifier(ctx context.Context, p vendors.ProjectRef) (string, error) {
	if p.Key != "" {
		return p.Key, nil
	}
	var kept string
	t.with(p.ID, func(s *project) { kept = s.identifier })
	if kept != "" {
		return kept, nil
	}
	r, err := t.projectRow(ctx, p)
	return r.Identifier, err
}

type optionRow struct {
	ID       ref     `json:"id"`
	Name     *string `json:"name"`
	Color    string  `json:"color"`
	Group    string  `json:"group"`
	Sequence float64 `json:"sequence"`
}

// options reads the statuses or the labels of a project.
func (t *tracker) options(ctx context.Context, path string, max int) ([]optionRow, error) {
	list, err := t.api.list(ctx, path, nil, max, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[optionRow](list)
	return slices.DeleteFunc(found, func(r optionRow) bool { return r.Name == nil }), err
}

func (r optionRow) option() source.StatusOption {
	return source.StatusOption{ID: string(r.ID), Name: *r.Name, Color: cmp.Or(r.Color, defColor), Group: r.Group}
}

func (t *tracker) Statuses(ctx context.Context, p vendors.ProjectRef) ([]source.StatusOption, error) {
	var kept cached[[]source.StatusOption]
	t.with(p.ID, func(s *project) { kept = s.statuses })
	if t.fresh(kept.at, statusAge) {
		return slices.Clone(kept.value), nil
	}
	found, err := t.options(ctx, t.projectPath(p)+"states/", 200)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(found, func(a, b optionRow) int { return cmp.Compare(a.Sequence, b.Sequence) })
	out := []source.StatusOption{}
	for _, r := range found {
		out = append(out, r.option())
	}
	t.with(p.ID, func(s *project) { s.statuses = cached[[]source.StatusOption]{out, t.env.Now()} })
	return slices.Clone(out), nil
}

func (t *tracker) Labels(ctx context.Context, p vendors.ProjectRef) ([]source.StatusOption, error) {
	found, err := t.options(ctx, t.projectPath(p)+"labels/", 500)
	if err != nil {
		return nil, err
	}
	out := []source.StatusOption{}
	for _, r := range found {
		o := r.option()
		o.Group = ""
		out = append(out, o)
	}
	slices.SortStableFunc(out, func(a, b source.StatusOption) int { return compareFold(a.Name, b.Name) })
	return out, nil
}

func (t *tracker) CreateLabel(ctx context.Context, p vendors.ProjectRef, name, color string) (string, error) {
	defer t.dropIndex(p.ID)
	var r struct {
		ID ref `json:"id"`
	}
	if err := t.post(ctx, t.projectPath(p)+"labels/", map[string]string{"name": name, "color": color}, &r); err != nil {
		return "", err
	}
	if r.ID == "" {
		return "", vendors.Decoding("Plane gave no id for the new label")
	}
	return string(r.ID), nil
}

func (t *tracker) AddLink(ctx context.Context, i vendors.ItemRef, link, title string) error {
	defer t.dropIndex(i.Project.ID)
	return t.post(ctx, t.itemPath(i)+"links/", map[string]string{"url": link, "title": title}, nil)
}

func (t *tracker) itemPath(i vendors.ItemRef) string {
	return t.projectPath(i.Project) + "issues/" + i.ID + "/"
}

func (t *tracker) ItemLabelIDs(ctx context.Context, i vendors.ItemRef) ([]string, error) {
	var r struct {
		ID     ref   `json:"id"`
		Labels []ref `json:"labels"`
	}
	if err := t.get(ctx, t.itemPath(i), nil, &r); err != nil {
		return nil, err
	}
	if r.ID == "" {
		return nil, vendors.Decoding("Plane gave no work item")
	}
	out := []string{}
	for _, l := range r.Labels {
		out = append(out, string(l))
	}
	return out, nil
}

func (t *tracker) Links(ctx context.Context, i vendors.ItemRef) ([]string, error) {
	list, err := t.api.list(ctx, t.itemPath(i)+"links/", nil, 200, nil)
	if err != nil {
		return nil, err
	}
	found, err := decodeRows[struct {
		URL string `json:"url"`
	}](list)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, l := range found {
		if l.URL != "" {
			out = append(out, l.URL)
		}
	}
	return out, nil
}

type attachmentRow struct {
	ID          ref    `json:"id"`
	Name        string `json:"name"`
	Size        *int   `json:"size"`
	ContentType string `json:"content_type"`
	CreatedAt   string `json:"created_at"`
	IsUploaded  *bool  `json:"is_uploaded"`
	Attributes  struct {
		Name string `json:"name"`
		Size int    `json:"size"`
		Type string `json:"type"`
	} `json:"attributes"`
}

func (t *tracker) Attachments(ctx context.Context, i vendors.ItemRef) ([]source.Attachment, error) {
	path := t.attachmentsPath(i)
	p, err := t.api.page(ctx, path, url.Values{"per_page": {"100"}})
	if err != nil {
		return nil, err
	}
	var list rows
	if _, err := list.add(p.Results); err != nil {
		return nil, err
	}
	found, err := decodeRows[attachmentRow](list.list)
	if err != nil {
		return nil, err
	}
	out := []source.Attachment{}
	for _, r := range found {
		name := cmp.Or(r.Name, r.Attributes.Name)
		if name == "" || r.IsUploaded != nil && !*r.IsUploaded {
			continue
		}
		size := r.Attributes.Size
		if r.Size != nil {
			size = *r.Size
		}
		out = append(out, source.Attachment{ID: string(r.ID), Name: name, Size: size, CreatedAt: parseTime(r.CreatedAt),
			MimeType: cmp.Or(r.ContentType, r.Attributes.Type, "application/octet-stream")})
	}
	slices.SortStableFunc(out, func(a, b source.Attachment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out, nil
}

func (t *tracker) attachmentsPath(i vendors.ItemRef) string {
	return t.api.v2() + "/projects/" + i.Project.ID + "/work-items/" + i.ID + "/attachments/"
}

// Attach asks Plane for a storage form, sends the file to storage, then marks the file as uploaded.
func (t *tracker) Attach(ctx context.Context, i vendors.ItemRef, f source.Upload) (string, error) {
	defer t.dropIndex(i.Project.ID)
	var r struct {
		AssetID    ref `json:"asset_id"`
		Attachment struct {
			ID ref `json:"id"`
		} `json:"attachment"`
		Form struct {
			URL    string         `json:"url"`
			Fields map[string]any `json:"fields"`
		} `json:"upload_data"`
	}
	path := t.attachmentsPath(i)
	if err := t.post(ctx, path, map[string]any{"name": f.Name, "size": len(f.Data), "type": f.MimeType}, &r); err != nil {
		return "", err
	}
	asset := string(cmp.Or(r.AssetID, r.Attachment.ID))
	if asset == "" || r.Form.URL == "" {
		return "", vendors.Decoding("Plane gave no upload form for " + f.Name)
	}
	if err := t.api.upload(ctx, r.Form.URL, r.Form.Fields, f); err != nil {
		return "", err
	}
	if err := t.patch(ctx, path+asset+"/", map[string]bool{"is_uploaded": true}); err != nil {
		return "", err
	}
	return asset, nil
}

// AttachmentURL uses the asset route, which also signs an attachment id.
func (t *tracker) AttachmentURL(ctx context.Context, _ vendors.ItemRef, a source.Attachment) (string, error) {
	return t.AssetURL(ctx, a.ID)
}

// AssetURL gives a link that is valid for one hour.
func (t *tracker) AssetURL(ctx context.Context, asset string) (string, error) {
	var r struct {
		URL string `json:"asset_url"`
	}
	if err := t.get(ctx, t.api.v1()+"/assets/"+url.PathEscape(asset)+"/", nil, &r); err != nil {
		return "", err
	}
	if r.URL == "" {
		return "", &vendors.Error{Kind: vendors.ErrNotFound}
	}
	return r.URL, nil
}

var assetRE = regexp.MustCompile(`!\[[^\]]*\]\(([0-9a-fA-F]{8}-[0-9a-fA-F-]{27})\)`)

func (t *tracker) AssetIDs(markdown string) []string {
	out := []string{}
	for _, m := range assetRE.FindAllStringSubmatch(markdown, -1) {
		out = append(out, m[1])
	}
	return out
}

// pending gives the work item ids that the last reads know as pending in the intake.
func (t *tracker) pending(projectID string) map[string]bool {
	out := map[string]bool{}
	t.with(projectID, func(s *project) { maps.Copy(out, s.pending) })
	return out
}
