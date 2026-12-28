package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/usage"
)

const (
	// maxRowsBody is the largest body of a POST of usage rows or span rows.
	maxRowsBody = 4 << 20
	// maxRowsPage is the largest limit of a page of rows.
	maxRowsPage = 1000
)

// RowHomes is the group as the usage routes use it (fleet.Roster). A group with a cloud has no home for the rows:
// each daemon keeps its own.
type RowHomes interface {
	HomeEndpoint() (base, token string, self bool)
	Info() (id, home string)
	Self() fleet.GroupMember
}

type rowHomes struct{ RowHomes }

func (h rowHomes) MirrorHome() (string, string, bool) { return h.HomeEndpoint() }

// NewRowForward makes the forward of the usage routes.
func NewRowForward(g RowHomes, client *http.Client) *Forward {
	return &Forward{g: rowHomes{g}, client: client, from: "This machine"}
}

// UsageRoutes are the routes of the usage rows, the spans, the agent time and the manual ties, and the action
// time.tie.
type UsageRoutes struct {
	st       *usage.Store
	accounts usage.AccountLinks
	coster   usage.UsageCoster // nil: no cost
	machine  string            // this daemon, for WhoCalls
	human    string            // the user of this machine, the actor of a human tie row
}

// NewUsageRoutes makes the routes.
func NewUsageRoutes(st *usage.Store, accounts usage.AccountLinks, coster usage.UsageCoster, machine, human string) *UsageRoutes {
	return &UsageRoutes{st: st, accounts: accounts, coster: coster, machine: machine, human: human}
}

// Routes gives the routes. Home has the rows of the group, so a member forwards each read and each tie.
func (rt *UsageRoutes) Routes(fwd *Forward) []Route {
	home := fwd.Wrap
	return []Route{
		{Pattern: "GET /v1/usage", Access: Member, Handle: home(rt.usage)},
		{Pattern: "POST /v1/usage/rows", Access: Member, Handle: rt.appendUsage},
		{Pattern: "GET /v1/usage/rows", Access: Member, Handle: rt.usageRows},
		{Pattern: "POST /v1/spans/rows", Access: Member, Handle: rt.appendSpans},
		{Pattern: "GET /v1/spans/rows", Access: Member, Handle: rt.spanRows},
		{Pattern: "GET /v1/items/{key}/time", Access: Member, Handle: home(rt.itemTime)},
		{Pattern: "GET /v1/items/{key}/spans", Access: Member, Handle: home(rt.itemSpans)},
		{Pattern: "POST /v1/spans/ties", Access: Member, Handle: home(rt.tie)},
		{Pattern: "GET /v1/spans/untied", Access: Member, Handle: home(rt.untiedSessions)},
	}
}

func (rt *UsageRoutes) appendUsage(w http.ResponseWriter, req *http.Request) {
	if c, ok := CallerFrom(req.Context()); !ok || c.Loopback || !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "only a daemon of the group sends usage rows")
		return
	}
	var body usage.TokenUsageAppend
	if !Decode(w, req, maxRowsBody, "", &body) {
		return
	}
	if len(body.Rows) > usage.MaxUsageAppend {
		WriteError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("at most %d rows", usage.MaxUsageAppend))
		return
	}
	for i, u := range body.Rows {
		if _, err := usage.NormalizeUsage(u); err != nil {
			WriteError(w, http.StatusBadRequest, fmt.Sprintf("rows[%d]: %v", i, err))
			return
		}
	}
	rows, err := rt.st.AppendUsage(req.Context(), body.Rows)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	head, _ := rt.st.UsageHead(req.Context())
	WriteJSON(w, http.StatusOK, usage.TokenUsageAppendResult{Accepted: len(rows), Head: head})
}

func (rt *UsageRoutes) usageRows(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, limit, ok := Cursor(w, q.Get("after"), q.Get("limit"))
	if !ok {
		return
	}
	page, err := rt.st.UsageTail(req.Context(), after, limit)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

func (rt *UsageRoutes) usage(w http.ResponseWriter, req *http.Request) {
	q, err := usage.ParseUsageQuery(req.URL.Query(), rt.st.Now(), time.Local)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := rt.st.Usage(req.Context(), q, rt.accounts, rt.coster)
	switch {
	case errors.Is(err, usage.ErrBadUsageQuery):
		WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		WriteJSON(w, http.StatusOK, page)
	}
}

// Cursor reads the after and limit of a page of rows. It writes the error reply and gives false for a bad value.
func Cursor(w http.ResponseWriter, a, l string) (after int64, limit int, ok bool) {
	var err error
	if a != "" {
		if after, err = strconv.ParseInt(a, 10, 64); err != nil || after < 0 {
			WriteError(w, http.StatusBadRequest, "after and before must be a seq")
			return 0, 0, false
		}
	}
	if l != "" {
		if limit, err = strconv.Atoi(l); err != nil || limit < 1 || limit > maxRowsPage {
			WriteError(w, http.StatusBadRequest, fmt.Sprintf("limit must be 1 to %d", maxRowsPage))
			return 0, 0, false
		}
	}
	return after, limit, true
}
