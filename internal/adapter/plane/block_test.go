package plane_test

import (
	"encoding/json"
	"testing"

	"github.com/oversire/cli/internal/adapter/adaptertest"
	"github.com/oversire/cli/internal/tracker/source"
	"github.com/oversire/cli/internal/vendors"
)

func TestSetBlock(t *testing.T) {
	const (
		start  = "<p>OverSire block ▾ (OverSire updates this part)</p>"
		end    = "<p>OverSire block ▴</p>"
		old    = "<ul><li><p>Session: working</p></li></ul>"
		fresh  = "<ul><li><p>Session: done</p></li></ul>"
		block  = start + fresh + end
		editor = `<p class="editor-paragraph-block">`
		person = `<p>Ask <mention-component entity_identifier="u1" entity_name="user_mention"></mention-component></p>` +
			`<ul data-type="taskList"><li data-checked="true"><p>done &amp; dusted</p></li></ul><image-component src="a1"></image-component>`
		later = `<p>A later note &nbsp;</p>`
	)
	legacy := "<p>Cat Eye block ▾ (Cat Eye updates this part)</p>" + old + "<p>Cat Eye block ▴</p>"
	work := vendors.ItemRef{Project: ocral, ID: "w1", Key: "OVERSIRE-1"}
	url := host + "/projects/" + pid + "/issues/w1/"
	for _, c := range []struct {
		name, body, want string // want "": no write
		fails            bool
	}{
		{name: "no block", body: person, want: person + block},
		{name: "a block", body: person + start + old + end + later, want: person + block + later},
		{name: "marker lines of the editor", body: editor + "OverSire block ▾ (OverSire updates this part)</p>" + old + editor + "OverSire block ▴</p>" + later, want: block + later},
		{name: "the old pair", body: person + legacy, want: person + block},
		{name: "two pairs", body: legacy + person + start + old + end, want: legacy + person + block},
		{name: "the same block", body: person + block + later},
		{name: "the same block with attributes of the editor", body: editor + "OverSire block ▾ (OverSire updates this part)</p>" +
			"<ul class=\"list\"><li>" + editor + "Session: done</p></li></ul>" + editor + "OverSire block ▴</p>"},
		{name: "a start with no end", body: person + start + old + later, fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			item, err := json.Marshal(map[string]string{"id": "w1", "description_html": c.body})
			check(t, err)
			answers := adaptertest.NewAnswers()
			answers.On("GET", url, adaptertest.Answer{Body: string(item)})
			answers.On("PATCH", url, adaptertest.Answer{Body: "{}"})
			p := build(t, vendors.Account{ID: ocral.Account, Token: token}, env(answers, newClock())).(source.BlockWriter)
			changed, err := p.SetBlock(ctx, work, "- Session: done")
			if (err != nil) != c.fails || changed != (c.want != "") {
				t.Fatalf("changed %t, error %v", changed, err)
			}
			got := ""
			if list := answers.Requests(); len(list) > 1 {
				var sent struct {
					HTML string `json:"description_html"`
				}
				check(t, json.NewDecoder(list[1].Body).Decode(&sent))
				got = sent.HTML
			}
			if got != c.want {
				t.Errorf("sent:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}
