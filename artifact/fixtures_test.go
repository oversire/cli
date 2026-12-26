package artifact_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/trebi-ai/trebi-artifacts"

	"github.com/oversire/cli/artifact"
	art "github.com/oversire/cli/internal/artifact"
	"github.com/oversire/cli/internal/core/event"
)

// agent is an agent that answers a comment from the CLI.
var agent = artifact.Actor{Type: event.ActorAgent, Name: "claude", Via: "cli"}

// cta is the anchor of the comment tests: the element with the data-oid cta-start.
var cta = artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: "cta-start", Tag: "button", Text: "Get started"}}

// review is the artifact of the store tests.
const review = "ui-preview-7k2q"

// commentStore opens a comment store in a temporary folder.
func commentStore(t *testing.T) *art.CommentStore {
	t.Helper()
	c, err := art.OpenCommentStore(t.TempDir(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// writeComment keeps a pending comment of a person on v1 of the artifact id.
func writeComment(t *testing.T, c *art.CommentStore, id, text string) artifacts.Comment {
	t.Helper()
	com, err := c.New(context.Background(), id, artifacts.CommentNewArgs{Version: 1, Anchor: cta, Text: text}, human)
	if err != nil {
		t.Fatal(err)
	}
	return com
}

// elementWith gives the anchor of the button with the data-oid and the text.
func elementWith(oid, text string) artifacts.Anchor {
	return artifacts.Anchor{Element: &artifacts.ElementAnchor{OID: oid, Tag: "button", Text: text}}
}

// agentThread adds an open comment of an agent on version n of the artifact id, at the anchor a.
func agentThread(t *testing.T, c *art.CommentStore, id string, n int, a artifacts.Anchor) artifacts.Comment {
	t.Helper()
	com, err := c.New(context.Background(), id, artifacts.CommentNewArgs{Version: n, Anchor: a, Text: "A thread."}, agent)
	if err != nil {
		t.Fatal(err)
	}
	return com
}

// pngBytes is the head of a PNG file.
var pngBytes = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0}

// upload sends a file to the uploads of the artifact checklist, as its page does, and gives its path.
func upload(t *testing.T, d *art.PageData, name, mime string, raw []byte) artifacts.AssetsPutResult {
	t.Helper()
	m := &artifacts.Manifest{Type: artifacts.KindApp, Entry: "index.html", Capabilities: map[string]json.RawMessage{"assets": json.RawMessage(`{}`)}}
	page := artifacts.Page{Version: artifacts.Version{ArtifactID: "checklist", N: 1, Manifest: m}, Cap: artifacts.Cap{ArtifactID: "checklist", N: 1, Viewer: artifacts.ViewerOwner}}
	args, _ := json.Marshal(artifacts.AssetsPutArgs{Name: name, MIME: mime, ContentBase64: base64.StdEncoding.EncodeToString(raw)})
	res, err := d.Assets().Handle(context.Background(), page, artifacts.Request{V: artifacts.Protocol, Type: artifacts.FrameRequest, ID: "r1", Capability: artifacts.CapAssets, Method: "put", Args: args})
	out, ok := res.(artifacts.AssetsPutResult)
	if err != nil || !ok {
		t.Fatalf("%s: %v %+v", name, err, res)
	}
	return out
}
