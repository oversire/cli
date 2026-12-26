package artifact

import (
	"context"
	"fmt"
	"strings"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/settings"
)

// Move moves the artifacts of a project, or one artifact, to another target: the latest version
// is published again on the new target, the ticket gets the link of the new target, and each move
// writes artifact.moved. A page that the new target cannot serve stays where it is and goes to
// Kept with the reason; the old copies stay in the record. Errors: Invalid when both or neither
// of project and id are given, for a bad target, or for a bare claude (a move has no session to
// name the account); NotFound for an unknown artifact; a store error. A project with no artifacts
// gives an empty result, not an error.
func (s *Service) Move(ctx context.Context, in ArtifactMove, agent string) (ArtifactMoveResult, error) {
	switch {
	case (in.Project == "") == (in.ID == ""):
		return ArtifactMoveResult{}, app.Refuse(app.Invalid, "Give --project <P> or <id>.")
	}
	kind, account, err := settings.ParseArtifactTarget(in.To)
	if err != nil {
		return ArtifactMoveResult{}, app.Refuse(app.Invalid, "%s", err)
	}
	if kind == "claude" && account == "" {
		return ArtifactMoveResult{}, app.Refuse(app.Invalid, "Give --to claude:<name>.")
	}
	var recs []Record
	if in.Project != "" {
		recs = s.book.List(Filter{Project: in.Project})
	} else {
		rec, ok := s.book.Resolve(in.ID)
		if !ok {
			return ArtifactMoveResult{}, app.Refuse(app.NotFound, "No artifact %s.", in.ID)
		}
		recs = []Record{rec}
	}
	out := ArtifactMoveResult{Moved: []ArtifactAnswer{}, Kept: []ArtifactAnswer{}}
	for _, rec := range recs {
		ans, moved, err := s.moveOne(ctx, rec, in.To, agent)
		if err != nil {
			return ArtifactMoveResult{}, err
		}
		if moved {
			out.Moved = append(out.Moved, ans)
			continue
		}
		out.Kept = append(out.Kept, ans)
	}
	return out, nil
}

// moveOne moves one artifact to target. It gives the answer and whether the artifact moved; the
// record changes only when it moves. The old copies stay, and the new copy replaces the copy of
// the new target when there was one.
func (s *Service) moveOne(ctx context.Context, rec Record, target, agent string) (ArtifactAnswer, bool, error) {
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	kept := func(reason string) (ArtifactAnswer, bool, error) {
		ans := ArtifactAnswer{Artifact: s.row(rec), Version: latest, Next: ArtifactNext{Next: "refused", Reason: reason}}
		return ans, false, nil
	}
	if latest == 0 {
		return kept(fmt.Sprintf("%s has no version of %s.", firstTicket(rec), rec.Name))
	}
	fit, reason := FitOf(reportOf(rec), target)
	if fit == FitRefused {
		return kept(reason)
	}
	from := rec.Target
	now := s.now().UTC()
	copy := ArtifactCopy{Target: target, Version: latest, At: now}
	next := ArtifactNext{Next: "done"}
	switch {
	case target == "mac":
		copy = s.publishMac(&rec, latest)
		if fit == FitPartial {
			copy.Reason = reason
		}
		next.Link = copy.URL
	case strings.HasPrefix(target, "claude"):
		// A move has no session: the copy waits, and the next Claude session gets it from pending.
		account, err := s.claudeAccount(target, s.targets.Projects[rec.Project], "")
		if err != nil {
			return kept(err.Error())
		}
		copy, next, err = s.offerClaude(ctx, &rec, latest, account, fit, ArtifactPut{ID: rec.ID, Name: rec.Name, To: target, Agent: agent})
		if err != nil {
			return ArtifactAnswer{}, false, err
		}
	}
	if copy.State == ArtifactFailed {
		// The target took the format, but the publish broke: the artifact moves, without a link.
		reason = copy.Reason
		next = ArtifactNext{Next: "refused", Reason: reason}
	}
	rec.Target = target
	rec.Copies[target] = copy
	rec.UpdatedAt = now
	if copy.State == ArtifactPublished {
		s.linkTicket(ctx, &rec, target, s.trackerURL(rec, target), agent)
	}
	if err := s.book.Put(rec); err != nil {
		return ArtifactAnswer{}, false, err
	}
	actorType, actor := event.ActorHuman, "you"
	if agent != "" {
		actorType, actor = event.ActorAgent, agent
	}
	s.event(ctx, rec, ArtifactPut{Agent: agent}, KindArtifactMoved, actorType, actor, "cli",
		fmt.Sprintf("Moved %s v%d of %s from %s to %s", rec.Name, latest, firstTicket(rec), from, target),
		map[string]any{"id": rec.ID, "name": rec.Name, "from": from, "to": target, "version": latest})
	s.changed(rec)
	return ArtifactAnswer{Artifact: s.row(rec), Version: latest, Next: next}, true, nil
}
