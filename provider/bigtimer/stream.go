package bigtimer

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/oversire/cli/provider"
)

// LiveFeedTimeout: two keep-alives of 25 s and a margin.
func (t *tracker) LiveFeedTimeout() time.Duration { return time.Minute }

// LiveFeed reads the event stream. The data of an event is not read: the caller polls from its own cursor.
func (t *tracker) LiveFeed(ctx context.Context, lastID string, got func(provider.LiveSignal)) error {
	header := http.Header{}
	header.Set("Accept", "text/event-stream")
	header.Set("Accept-Encoding", "identity")
	header.Set("Cache-Control", "no-cache")
	if lastID != "" {
		header.Set("Last-Event-ID", lastID)
	}
	resp, err := t.c.open(ctx, http.MethodGet, "/v1/stream", nil, header, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return provider.Vendor("not_a_stream", "The server did not answer with an event stream.")
	}
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, 1<<20)
	var event, id string
	pending := false // the lines of an event that no blank line has ended
	for lines.Scan() {
		line := lines.Text()
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch {
		case line == "":
			if pending {
				got(signal(event, id))
			}
			event, id, pending = "", "", false
		case name == "": // a keep-alive starts with ":"
			got(provider.LiveSignal{Kind: provider.LiveAlive})
		case name == "retry":
			got(provider.LiveSignal{Kind: provider.LiveAlive})
		case name == "event":
			event, pending = value, true
		case name == "id":
			id, pending = value, true
		case name == "data":
			pending = true
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err = lines.Err()
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return provider.Transport(err)
}

func signal(event, id string) provider.LiveSignal {
	switch event {
	case "changes":
		return provider.LiveSignal{Kind: provider.LiveChanged, ID: id}
	case "resync":
		return provider.LiveSignal{Kind: provider.LiveResync, ID: id}
	}
	return provider.LiveSignal{Kind: provider.LiveAlive, ID: id}
}
