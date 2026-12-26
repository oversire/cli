package server

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/oversire/cli/internal/flow/worker"
)

const maxWorkerBody = 1 << 16

// WorkerRoutes serves the worker API. Only the local CLI calls it, so each route is for loopback.
type WorkerRoutes struct{ e *worker.Engine }

func NewWorkerRoutes(e *worker.Engine) *WorkerRoutes { return &WorkerRoutes{e: e} }

func (rt *WorkerRoutes) Routes() []Route {
	return []Route{
		{Pattern: "POST /v1/workers", Access: LoopbackOnly, Handle: rt.start},
		{Pattern: "GET /v1/workers/{id}", Access: LoopbackOnly, Handle: rt.get},
		{Pattern: "POST /v1/workers/{id}/done", Access: LoopbackOnly, Handle: rt.done},
		{Pattern: "POST /v1/workers/{id}/escalate", Access: LoopbackOnly, Handle: rt.escalate},
		{Pattern: "POST /v1/workers/{id}/send", Access: LoopbackOnly, Handle: rt.send},
		{Pattern: "POST /v1/workers/{id}/answer", Access: LoopbackOnly, Handle: rt.answer},
		{Pattern: "POST /v1/workers/{id}/interrupt", Access: LoopbackOnly, Handle: rt.interrupt},
		{Pattern: "POST /v1/workers/{id}/stop", Access: LoopbackOnly, Handle: rt.stop},
		{Pattern: "GET /v1/workers/{id}/read", Access: LoopbackOnly, Handle: rt.read},
		{Pattern: "GET /v1/workers/{id}/wait", Access: LoopbackOnly, Handle: rt.wait},
		{Pattern: "GET /v1/workers/{id}/brief", Access: LoopbackOnly, Handle: rt.brief},
		{Pattern: "PUT /v1/workers/{id}/cursors/{reader}", Access: LoopbackOnly, Handle: rt.commit},
	}
}

func (rt *WorkerRoutes) read(w http.ResponseWriter, r *http.Request) {
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "The limit is not a number.")
			return
		}
		limit = n
	}
	out, err := rt.e.Read(r.Context(), r.PathValue("id"), r.URL.Query().Get("reader"), limit)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

func (rt *WorkerRoutes) wait(w http.ResponseWriter, r *http.Request) {
	max := worker.MaxWait
	if raw := r.URL.Query().Get("max"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "The max is not a duration.")
			return
		}
		max = d
	}
	out, err := rt.e.Wait(r.Context(), r.PathValue("id"), max)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

func (rt *WorkerRoutes) brief(w http.ResponseWriter, r *http.Request) {
	out, err := rt.e.Brief(r.Context(), r.PathValue("id"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, out)
}

// noContent answers 204 for a call without a result, else the error.
func noContent(w http.ResponseWriter, err error) {
	if err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt *WorkerRoutes) start(w http.ResponseWriter, r *http.Request) {
	var req worker.StartRequest
	if !Decode(w, r, maxWorkerBody, "The body is not valid JSON: ", &req) {
		return
	}
	rec, reused, err := rt.e.Start(r.Context(), req)
	var held *worker.HeldError
	switch {
	case errors.As(err, &held):
		WriteJSON(w, http.StatusConflict, worker.HeldReply{Error: held.Error(), Held: held.Hold})
	case err != nil:
		Fail(w, err)
	default:
		WriteJSON(w, http.StatusOK, worker.Started{Record: rec, Reused: reused})
	}
}

func (rt *WorkerRoutes) get(w http.ResponseWriter, r *http.Request) {
	rec, err := rt.e.Get(r.PathValue("id"))
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, rec)
}

func (rt *WorkerRoutes) done(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Verdict string `json:"verdict"`
		Note    string `json:"note"`
	}
	if !Decode(w, r, maxWorkerBody, "The body is not valid JSON: ", &b) {
		return
	}
	rec, err := rt.e.Done(r.Context(), r.PathValue("id"), b.Verdict, b.Note)
	if err != nil {
		Fail(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, rec)
}

func (rt *WorkerRoutes) escalate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Question string `json:"question"`
	}
	if !Decode(w, r, maxWorkerBody, "The body is not valid JSON: ", &b) {
		return
	}
	noContent(w, rt.e.Escalate(r.Context(), r.PathValue("id"), b.Question, worker.ReasonOverseer))
}

func (rt *WorkerRoutes) send(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Text string `json:"text"`
	}
	if !Decode(w, r, maxWorkerBody, "The body is not valid JSON: ", &b) {
		return
	}
	noContent(w, rt.e.Send(r.Context(), r.PathValue("id"), b.Text))
}

func (rt *WorkerRoutes) answer(w http.ResponseWriter, r *http.Request) {
	var a worker.Answer
	if !Decode(w, r, maxWorkerBody, "The body is not valid JSON: ", &a) {
		return
	}
	noContent(w, rt.e.Answer(r.Context(), r.PathValue("id"), a))
}

func (rt *WorkerRoutes) interrupt(w http.ResponseWriter, r *http.Request) {
	noContent(w, rt.e.Interrupt(r.Context(), r.PathValue("id")))
}

func (rt *WorkerRoutes) stop(w http.ResponseWriter, r *http.Request) {
	noContent(w, rt.e.Stop(r.Context(), r.PathValue("id")))
}

func (rt *WorkerRoutes) commit(w http.ResponseWriter, r *http.Request) {
	var c worker.Cursor
	if !Decode(w, r, maxWorkerBody, "The body is not valid JSON: ", &c) {
		return
	}
	if err := rt.e.Commit(r.PathValue("id"), r.PathValue("reader"), c.Seq); err != nil {
		Fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
