package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/agent"
)

// modelProbeTimeout holds a model probe that starts a CLI. The agent-wire cache answers the next calls.
const modelProbeTimeout = 30 * time.Second

// ModelLister lists the models of a harness (agentwire.Runtime, with its cache).
type ModelLister interface {
	Models(ctx context.Context, h agentwire.Harness, q agentwire.ModelQuery) ([]agentwire.ModelInfo, error)
}

type modelRoutes struct {
	lister ModelLister
	log    *slog.Logger
}

// AgentModelRoutes gives the route of the models of a harness.
func AgentModelRoutes(lister ModelLister, log *slog.Logger) []Route {
	rt := modelRoutes{lister, log}
	return []Route{
		{Pattern: "GET /v1/agents/{agent}/models", Access: Member, Handle: rt.models},
	}
}

// models gives an empty list and a reason when the CLI cannot list. The app then uses its own list.
func (rt modelRoutes) models(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("agent")
	h := agentwire.Harness(id)
	if h == agentwire.Fake || h == agentwire.Native || !slices.Contains(agentwire.Harnesses(), h) {
		WriteError(w, http.StatusNotFound, "The agent "+id+" is not known.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), modelProbeTimeout)
	defer cancel()
	list, err := rt.lister.Models(ctx, h, agentwire.ModelQuery{})
	out := agent.AgentModels{Agent: id, Models: []agent.AgentModel{}, Source: agent.ModelSourceWire}
	switch {
	case errors.Is(err, agentwire.ErrUnsupported):
		out.Source, out.Reason = agent.ModelSourceNone, id+" cannot list its models."
	case err != nil:
		rt.log.WarnContext(r.Context(), "agent models", "agent", id, "err", err)
		out.Source, out.Reason = agent.ModelSourceNone, err.Error()
	}
	for _, m := range list {
		out.Models = append(out.Models, agent.AgentModel{ID: m.ID, Name: m.Name, Description: m.Description, IsDefault: m.Default})
	}
	WriteJSON(w, http.StatusOK, out)
}
