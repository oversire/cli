package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
)

// ImportEngine takes the AI engine of the config file of the app, one time: when the book has no engine section.
// It never writes that file. No file gives the defaults. An empty path is no app.
func (b *Book) ImportEngine(path string) error {
	return b.importApp(path, Engine, func(app map[string]any) map[string]any {
		ai, _ := app["ai"].(map[string]any)
		got := map[string]any{}
		for k := range defaultOf(Engine) {
			if e, ok := ai[k]; ok {
				got[k] = e
			}
		}
		return got
	})
}

// ImportNotices takes the notification settings of the config file of the app, as ImportEngine does.
func (b *Book) ImportNotices(path string) error {
	return b.importApp(path, Notices, func(app map[string]any) map[string]any {
		got := map[string]any{}
		take := func(key, from string, in map[string]any) {
			def, _ := defaultOf(Notices)[key].(map[string]any)
			v, ok := in[from]
			switch m, isMap := v.(map[string]any); {
			case ok && isMap && def != nil:
				maps.Copy(def, m)
				got[key] = def
			case ok:
				got[key] = v
			}
		}
		projects, _ := app["projects"].(map[string]any)
		machines, _ := app["machines"].(map[string]any)
		take("ci", "notifications", app)
		take("items", "notifications", projects)
		take("unreadDot", "menuDot", projects)
		take("mutedMachines", "muted", machines)
		return got
	})
}

// importApp takes a section from the config file of the app, one time: when the book does not have the section.
func (b *Book) importApp(path string, s Section, pick func(app map[string]any) map[string]any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, have := b.file.Sections[s]; have || b.bad != nil || path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// The error has no text of the file: it can hold a key.
	app, err := DecodeObject(raw)
	if err != nil {
		return fmt.Errorf("%s is not valid JSON", path)
	}
	got := pick(app)
	if len(got) == 0 {
		return nil
	}
	v := defaultOf(s)
	maps.Copy(v, got)
	if !valid(s, v) {
		return fmt.Errorf("the %s settings of %s are not valid", s.Title(), path)
	}
	return b.save(map[Section]entry{s: {Value: canon(v)}})
}
