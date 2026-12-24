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
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, have := b.file.Sections[Engine]; have || b.bad != nil || path == "" {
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
	app, err := decodeObject(raw)
	if err != nil {
		return fmt.Errorf("%s is not valid JSON", path)
	}
	ai, _ := app["ai"].(map[string]any)
	v := defaultOf(Engine)
	got := map[string]any{}
	for k := range v {
		if e, ok := ai[k]; ok {
			got[k] = e
		}
	}
	if len(got) == 0 {
		return nil
	}
	maps.Copy(v, got)
	if !valid(Engine, v) {
		return fmt.Errorf("the AI settings of %s are not valid", path)
	}
	return b.save(map[Section]entry{Engine: {Value: canon(v)}})
}
