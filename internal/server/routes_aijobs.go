package server

import (
	"errors"
	"net/http"

	"github.com/oversire/cli/internal/flow/aijobs"
	"github.com/oversire/cli/internal/session"
)

const maxAboutBody = 64 << 10

// DigestRoutes serves the last digest record. home sends a call to the machine that writes it.
func DigestRoutes(o aijobs.Options, home func(http.HandlerFunc) http.HandlerFunc) []Route {
	return []Route{{Pattern: "GET /v1/ci/digest", Access: Member, Handle: home(func(w http.ResponseWriter, _ *http.Request) {
		WriteJSON(w, http.StatusOK, o.LastDigest())
	})}}
}

type summaryRoutes struct {
	s       *aijobs.Summaries
	members Members
}

// SummaryRoutes gives the summary routes of the sessions of this machine. With ?machine=, a call goes to that member.
func SummaryRoutes(s *aijobs.Summaries, members Members) []Route {
	rt := summaryRoutes{s, members}
	route := func(pattern string, next http.HandlerFunc) Route {
		return Route{Pattern: pattern, Access: Member, Handle: OnMember(members, aijobs.SummaryWait, next)}
	}
	return []Route{
		route("GET /v1/sessions/{id}/summary", rt.get),
		route("POST /v1/sessions/{id}/summary", rt.create),
		route("POST /v1/sessions/{id}/about", rt.about),
	}
}

// get answers null for a session with no summary.
func (rt summaryRoutes) get(w http.ResponseWriter, r *http.Request) {
	var out *session.SessionSummary
	if got, ok := rt.s.Get(r.PathValue("id")); ok {
		out = &got
	}
	WriteJSON(w, http.StatusOK, out)
}

func (rt summaryRoutes) create(w http.ResponseWriter, r *http.Request) {
	out, err := rt.s.Make(r.Context(), r.PathValue("id"))
	rt.reply(w, out, err)
}

func (rt summaryRoutes) about(w http.ResponseWriter, r *http.Request) {
	var in aijobs.AboutRequest
	if !Decode(w, r, maxAboutBody, "", &in) {
		return
	}
	answer, err := rt.s.About(r.Context(), r.PathValue("id"), in.Question)
	rt.reply(w, aijobs.AboutReply{Answer: answer}, err)
}

// reply writes out, or the text of err: for example the reason that no AI engine is ready.
func (rt summaryRoutes) reply(w http.ResponseWriter, out any, err error) {
	switch {
	case errors.Is(err, aijobs.ErrNoSession):
		WriteError(w, http.StatusNotFound, "No session with this id on "+rt.members.Self().Machine+".")
	case err != nil:
		WriteError(w, http.StatusConflict, err.Error())
	default:
		WriteJSON(w, http.StatusOK, out)
	}
}
