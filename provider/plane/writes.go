package plane

import (
	"context"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

// The app makes all changes until OVERSIRE-1232. Each write makes no call.

// capWrite names the writes that have no capability in the seams.
const capWrite provider.Capability = "write"

func (t *tracker) Create(context.Context, wire.ProjectRef, provider.ItemDraft) (wire.ItemRef, error) {
	return wire.ItemRef{}, provider.Unsupported(capWrite)
}

func (t *tracker) Update(context.Context, wire.ItemRef, wire.ItemPatch) error {
	return provider.Unsupported(capWrite)
}

func (t *tracker) Comment(context.Context, wire.ItemRef, string) error {
	return provider.Unsupported(capWrite)
}

func (t *tracker) Triage(context.Context, wire.ProjectRef, provider.IntakeItem, provider.IntakeAction) error {
	return provider.Unsupported(provider.CapIntake)
}

func (t *tracker) CreateLabel(context.Context, wire.ProjectRef, string, string) (string, error) {
	return "", provider.Unsupported(provider.CapLabels)
}

func (t *tracker) AddLink(context.Context, wire.ItemRef, string, string) error {
	return provider.Unsupported(provider.CapLinks)
}

func (t *tracker) Relate(context.Context, wire.ItemRef, wire.RelationPatch) error {
	return provider.Unsupported(provider.CapRelations)
}

func (t *tracker) CreateEpic(context.Context, wire.ProjectRef, provider.EpicDraft) (provider.Epic, error) {
	return provider.Epic{}, provider.Unsupported(provider.CapEpics)
}

func (t *tracker) UpdateEpic(context.Context, provider.Epic, provider.EpicPatch) (provider.Epic, error) {
	return provider.Epic{}, provider.Unsupported(provider.CapEpics)
}

func (t *tracker) SetEpic(context.Context, wire.ItemRef, string) error {
	return provider.Unsupported(provider.CapEpics)
}
