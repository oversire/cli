package server

import (
	"net/http"
	"path/filepath"

	"github.com/oversire/cli/internal/code/binding"
)

const maxBindingsBody = 4 << 20

// BindingRoutes are the /v1/worktree-bindings routes.
type BindingRoutes struct{ index *binding.Index }

// NewBindingRoutes makes the routes.
func NewBindingRoutes(x *binding.Index) BindingRoutes { return BindingRoutes{x} }

// Routes serves GET /v1/worktree-bindings (the query key=, parent= or dir= narrows the page),
// and PUT /v1/worktree-bindings (the home sends all bindings).
func (rt BindingRoutes) Routes() []Route {
	return []Route{
		{Pattern: "GET /v1/worktree-bindings", Access: Member, Handle: rt.list},
		{Pattern: "PUT /v1/worktree-bindings", Access: Member, Handle: rt.put},
	}
}

func (rt BindingRoutes) put(w http.ResponseWriter, r *http.Request) {
	var page binding.WorktreeBindingsPage
	if !Decode(w, r, maxBindingsBody, "", &page) {
		return
	}
	if err := rt.index.Put(r.Context(), page.Bindings); err != nil {
		WriteError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (rt BindingRoutes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page := binding.WorktreeBindingsPage{Bindings: []binding.WorktreeBinding{}}
	switch {
	case q.Get("key") != "":
		if b, ok := rt.index.Get(q.Get("key")); ok {
			page.Bindings = append(page.Bindings, b)
		}
	case q.Get("parent") != "":
		page.Bindings = rt.index.Children(q.Get("parent"))
	case q.Has("dir"):
		dir := q.Get("dir")
		if !filepath.IsAbs(dir) {
			WriteError(w, http.StatusBadRequest, "The dir must be an absolute path.")
			return
		}
		if b, ok := rt.index.At(dir); ok {
			page.Bindings = append(page.Bindings, b)
		}
	default:
		page.Bindings = rt.index.All()
	}
	WriteJSON(w, http.StatusOK, page)
}

// WorktreeRoutes is GET /v1/worktrees.
type WorktreeRoutes struct{ scanner *binding.Scanner }

// NewWorktreeRoutes makes the route.
func NewWorktreeRoutes(s *binding.Scanner) WorktreeRoutes { return WorktreeRoutes{s} }

// Routes gives GET /v1/worktrees.
func (rt WorktreeRoutes) Routes() []Route {
	return []Route{{Pattern: "GET /v1/worktrees", Access: Member, Handle: rt.list}}
}

func (rt WorktreeRoutes) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dir := q.Get("dir")
	if dir != "" && !filepath.IsAbs(dir) {
		WriteError(w, http.StatusBadRequest, "The dir must be an absolute path.")
		return
	}
	WriteJSON(w, http.StatusOK, rt.scanner.Worktrees(r.Context(), q.Get("changed") == "1", dir))
}
