package artifact

import (
	"context"
	"fmt"
	"strings"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// Move moves the artifacts of a project, or one artifact, to another target: the latest version
// is published again on the new target, the ticket gets the link of the new target, and each move
// writes artifact.moved. A page that the new target cannot serve stays where it is and goes to
// Kept with the reason; the old copies stay in the record. Errors: Invalid when both or neither
// of project and key are given, for a bad target, or for a bare claude (a move has no session to
// name the account); NotFound for an unknown artifact; a store error. A project with no artifacts
// gives an empty result, not an error.
func (s *Service) Move(ctx context.Context, in wire.ArtifactMove, agent string) (wire.ArtifactMoveResult, error) {
	switch {
	case (in.Project == "") == (in.Key == ""):
		return wire.ArtifactMoveResult{}, server.Refuse(server.Invalid, "Give --project <P> or <KEY> <name>.")
	case in.Key != "" && in.Name == "":
		return wire.ArtifactMoveResult{}, server.Refuse(server.Invalid, "Give the name of the artifact of %s.", in.Key)
	}
	kind, account, err := wire.ParseArtifactTarget(in.To)
	if err != nil {
		return wire.ArtifactMoveResult{}, server.Refuse(server.Invalid, "%s", err)
	}
	if kind == "claude" && account == "" {
		return wire.ArtifactMoveResult{}, server.Refuse(server.Invalid, "Give --to claude:<name>.")
	}
	var recs []Record
	if in.Project != "" {
		recs = s.book.List(Filter{Project: in.Project})
	} else {
		rec, ok := s.book.Get(in.Key, in.Name)
		if !ok {
			return wire.ArtifactMoveResult{}, server.Refuse(server.NotFound, "%s has no artifact %s.", in.Key, in.Name)
		}
		recs = []Record{rec}
	}
	out := wire.ArtifactMoveResult{Moved: []wire.ArtifactAnswer{}, Kept: []wire.ArtifactAnswer{}}
	for _, rec := range recs {
		ans, moved, err := s.moveOne(ctx, rec, in.To, agent)
		if err != nil {
			return wire.ArtifactMoveResult{}, err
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
func (s *Service) moveOne(ctx context.Context, rec Record, target, agent string) (wire.ArtifactAnswer, bool, error) {
	latest := 0
	for _, v := range rec.Versions {
		if v.N > latest {
			latest = v.N
		}
	}
	kept := func(reason string) (wire.ArtifactAnswer, bool, error) {
		ans := wire.ArtifactAnswer{Artifact: s.row(rec), Version: latest, Next: wire.ArtifactNext{Next: "refused", Reason: reason}}
		return ans, false, nil
	}
	if latest == 0 {
		return kept(fmt.Sprintf("%s has no version of %s.", rec.Key, rec.Name))
	}
	fit, reason := FitOf(artifacts.Report{Tier: artifacts.Tier(rec.Tier), Uses: rec.Uses}, target)
	if fit == FitRefused {
		return kept(reason)
	}
	from := rec.Target
	now := s.now().UTC()
	copy := wire.ArtifactCopy{Target: target, Version: latest, At: now}
	next := wire.ArtifactNext{Next: "done"}
	switch {
	case target == "mac":
		copy = s.publishMac(&rec, latest)
		if fit == FitPartial {
			copy.Reason = reason
		}
		next.Link = copy.URL
	case target == "trebi":
		copy = s.publishTrebi(ctx, &rec, latest)
		next.Link = copy.URL
	case strings.HasPrefix(target, "claude"):
		// A move has no session: the copy waits, and the next Claude session gets it from pending.
		account, err := s.claudeAccount(target, s.targets.Projects[ProjectOf(rec.Key)], "")
		if err != nil {
			return kept(err.Error())
		}
		copy, next, err = s.offerClaude(ctx, &rec, latest, account, fit, wire.ArtifactPut{Key: rec.Key, Name: rec.Name, To: target, Agent: agent})
		if err != nil {
			return wire.ArtifactAnswer{}, false, err
		}
	}
	if copy.State == wire.ArtifactFailed {
		// The target took the format, but the publish broke: the artifact moves, without a link.
		reason = copy.Reason
		next = wire.ArtifactNext{Next: "refused", Reason: reason}
	}
	rec.Target = target
	rec.Copies[target] = copy
	rec.UpdatedAt = now
	if copy.State == wire.ArtifactPublished {
		s.linkTicket(ctx, &rec, target, s.trackerURL(rec, target), agent)
	}
	if err := s.book.Put(rec); err != nil {
		return wire.ArtifactAnswer{}, false, err
	}
	actorType, actor := wire.ActorHuman, "you"
	if agent != "" {
		actorType, actor = wire.ActorAgent, agent
	}
	s.event(ctx, wire.ArtifactPut{Key: rec.Key, Name: rec.Name, Agent: agent}, wire.KindArtifactMoved, actorType, actor, "cli",
		fmt.Sprintf("Moved %s v%d of %s from %s to %s", rec.Name, latest, rec.Key, from, target),
		map[string]any{"name": rec.Name, "from": from, "to": target, "version": latest})
	s.changed(rec.Key, rec.Name)
	return wire.ArtifactAnswer{Artifact: s.row(rec), Version: latest, Next: next}, true, nil
}
