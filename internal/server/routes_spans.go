package server

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/oversire/cli/internal/usage"
)

func (rt *UsageRoutes) appendSpans(w http.ResponseWriter, req *http.Request) {
	if c, ok := CallerFrom(req.Context()); !ok || c.Loopback || !c.IsDaemon() {
		WriteError(w, http.StatusForbidden, "only a daemon of the group sends span rows")
		return
	}
	var body usage.AgentSpanAppend
	if !Decode(w, req, maxRowsBody, "", &body) {
		return
	}
	if len(body.Rows) > usage.MaxSpanAppend {
		WriteError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("at most %d rows", usage.MaxSpanAppend))
		return
	}
	for i, sp := range body.Rows {
		if _, err := usage.NormalizeSpan(sp); err != nil {
			WriteError(w, http.StatusBadRequest, fmt.Sprintf("rows[%d]: %v", i, err))
			return
		}
	}
	rows, err := rt.st.AppendSpans(req.Context(), body.Rows)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	head, _ := rt.st.SpansHead(req.Context())
	WriteJSON(w, http.StatusOK, usage.AgentSpanAppendResult{Accepted: len(rows), Head: head})
}

func (rt *UsageRoutes) spanRows(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	after, limit, ok := Cursor(w, q.Get("after"), q.Get("limit"))
	if !ok {
		return
	}
	page, err := rt.st.SpansTail(req.Context(), after, limit)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	WriteJSON(w, http.StatusOK, page)
}

func (rt *UsageRoutes) itemTime(w http.ResponseWriter, req *http.Request) {
	q, err := usage.ParseTimeQuery(req.PathValue("key"), req.URL.Query())
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := rt.st.Time(req.Context(), q)
	switch {
	case errors.Is(err, usage.ErrBadTimeQuery):
		WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		WriteJSON(w, http.StatusOK, page)
	}
}

func (rt *UsageRoutes) itemSpans(w http.ResponseWriter, req *http.Request) {
	v := req.URL.Query()
	q, err := usage.ParseTimeQuery(req.PathValue("key"), v)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error())
		return
	}
	after, limit, ok := Cursor(w, v.Get("after"), v.Get("limit"))
	if !ok {
		return
	}
	page, err := rt.st.ItemSpans(req.Context(), q.Item, usage.SpanFilter{Agent: q.Agent, Tree: q.Tree, Since: q.Since, Until: q.Until,
		After: after, Limit: limit})
	switch {
	case errors.Is(err, usage.ErrBadTimeQuery):
		WriteError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		WriteError(w, http.StatusInternalServerError, err.Error())
	default:
		WriteJSON(w, http.StatusOK, page)
	}
}
