package runtime

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/session"
)

// streamer has the chat view only.
type streamer struct {
	fake
	opened string
}

func (s *streamer) ID() string { return "str" }
func (s *streamer) Terminal(context.Context, session.DaemonSession) (Source, error) {
	return nil, ErrNoView
}
func (s *streamer) Chat(_ context.Context, d session.DaemonSession) (TurnSource, error) {
	s.opened = d.ID
	return nil, nil
}
func (s *streamer) StreamState() session.RuntimeStream {
	return session.RuntimeStream{State: session.StreamLive}
}

func TestRegistryOpensTheViewOfTheRuntime(t *testing.T) {
	st := &streamer{}
	r := NewRegistry(st, &fake{})
	ctx := context.Background()
	if _, err := r.Chat(ctx, session.DaemonSession{ID: "s-1", Runtime: "str"}); err != nil || st.opened != "s-1" {
		t.Fatal(err, st.opened)
	}
	if _, err := r.Terminal(ctx, session.DaemonSession{Runtime: "str"}); !errors.Is(err, ErrNoView) {
		t.Fatal(err)
	}
	for _, rt := range []string{"fake", "cli"} {
		if _, err := r.Chat(ctx, session.DaemonSession{Runtime: rt}); !errors.Is(err, ErrNoView) {
			t.Fatal(rt, err)
		}
	}
	status := r.Status(ctx)
	if !slices.Contains(status[1].Capabilities, CapSessionStream) || status[1].Stream == nil || status[1].Stream.State != session.StreamLive {
		t.Fatalf("%+v", status[1])
	}
	if slices.Contains(status[0].Capabilities, CapSessionStream) || status[0].Stream != nil {
		t.Fatalf("%+v", status[0])
	}
}
