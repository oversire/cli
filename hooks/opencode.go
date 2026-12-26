package hooks

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/wire"
)

//go:embed plugins/opencode.js
var openCodeJS []byte

//go:embed plugins/opencode-tui.js
var openCodeTUIJS []byte

var openCodePlugin = plugin{
	file:     ".config/opencode/plugins/oversire-hook.js",
	agentDir: ".config/opencode",
	tmpl:     openCodeJS,
	tools:    map[string]string{"shell": "Bash", "bash": "Bash", "edit": "Edit", "write": "Write", "task": "Task"},
}

var openCodeTUIPlugin = plugin{
	file:     ".config/opencode/plugins/oversire-hook-tui/tui.js",
	agentDir: ".config/opencode",
	tmpl:     openCodeTUIJS,
}

// ErrBadScreenConfig tells that the OpenCode screen config is not a JSONC object with a plugin list.
var ErrBadScreenConfig = errors.New("the OpenCode screen config is not a JSON object with a plugin list")

// OpenCode hooks the plugin folder of OpenCode. Agent "opencode2" is the name that Orca gives to OpenCode 2.
type OpenCode struct{ Agent string }

func (o OpenCode) Name() string { return cmp.Or(o.Agent, "opencode") }

func (OpenCode) ConfigPath(home string) string {
	return filepath.Join(home, filepath.FromSlash(openCodePlugin.file))
}

func (OpenCode) AgentDir(home string) string {
	return filepath.Join(home, filepath.FromSlash(openCodePlugin.agentDir))
}

func (OpenCode) Install(cfg []byte, exe string) ([]byte, error) {
	return openCodePlugin.install(cfg, exe)
}

func (OpenCode) Remove(cfg []byte) ([]byte, error) { return openCodePlugin.remove(cfg) }

func (o OpenCode) Status(cfg, _ []byte) wire.HarnessHooks {
	return wire.HarnessHooks{Name: o.Name(), Hooks: openCodePlugin.state(cfg)}
}

func (OpenCode) Exes(cfg []byte) []string {
	if exe, ok := pluginExe(cfg); ok {
		return []string{exe}
	}
	return nil
}

// Map uses the tool "question", not "AskUserQuestion": the question channel answers that one through the Claude form.
func (o OpenCode) Map(ev Event) (session.Patch, bool) {
	return eventMap{harness: o.Name(), questions: []string{"question"}}.patch(ev)
}

func (OpenCode) Reply() []byte { return []byte("{}\n") }

// Asks tells that the call needs the answer of the daemon.
func (OpenCode) Asks(event string) bool {
	switch event {
	case "StopFailure", LimitPending, LimitResume, FeedbackPending:
		return true
	}
	return false
}

// Feeds tells that FeedbackPending gives a text, and that the plugin confirms the prompt.
func (OpenCode) Feeds(event string) (bool, bool) {
	feeds := event == FeedbackPending
	return feeds, feeds
}

func (OpenCode) Feed(_ string, it FeedItem, harnessSession string) wire.HookAnswer {
	return wire.HookAnswer{Feedback: &wire.FeedbackOrder{Batch: it.Batch, SessionID: harnessSession, Text: it.Text}}
}

func (OpenCode) Deny(reason string) []byte { return denyReply(reason) }

func (OpenCode) Normalize(payload []byte) []byte { return openCodePlugin.normalize(payload) }

// Companions gives the screen plugin and its entry in the OpenCode screen config.
func (OpenCode) Companions(home string) []CompanionFile {
	tui := filepath.Join(home, filepath.FromSlash(openCodeTUIPlugin.file))
	entry := screenConfigEntry(home)
	return []CompanionFile{
		{
			Path:    tui,
			Install: openCodeTUIPlugin.install,
			Remove:  openCodeTUIPlugin.remove,
			State: func(cur []byte, _ string) (bool, error) {
				return openCodeTUIPlugin.state(cur) == wire.HooksInstalled, nil
			},
		},
		{
			Path: screenConfigPath(home),
			Install: func(cur []byte, _ string) ([]byte, error) {
				return screenConfigAdd(cur, entry)
			},
			Remove: func(cur []byte) ([]byte, error) {
				return screenConfigRemove(cur, entry)
			},
			State: func(cur []byte, _ string) (bool, error) {
				return screenConfigHas(cur, entry)
			},
		},
	}
}

// screenConfigEntry is the file URL of the screen plugin.
func screenConfigEntry(home string) string {
	return "file://" + filepath.ToSlash(filepath.Join(home, filepath.FromSlash(openCodeTUIPlugin.file)))
}

// screenConfigPath gives tui.jsonc when it exists, else tui.json.
func screenConfigPath(home string) string {
	dir := filepath.Join(home, ".config", "opencode")
	if _, err := os.Stat(filepath.Join(dir, "tui.jsonc")); err == nil {
		return filepath.Join(dir, "tui.jsonc")
	}
	return filepath.Join(dir, "tui.json")
}

type jsoncSpan struct {
	start, end int
}

type jsoncArray struct {
	open, close int
	elems       []jsoncSpan
}

type jsoncTop struct {
	open       int
	hasMembers bool
	plugin     *jsoncArray
}

type jsoncScanner struct {
	src []byte
	i   int
}

func (s *jsoncScanner) skipSpace() error {
	for s.i < len(s.src) {
		c := s.src[s.i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			s.i++
		case c == '/' && s.i+1 < len(s.src) && s.src[s.i+1] == '/':
			s.i += 2
			for s.i < len(s.src) && s.src[s.i] != '\n' {
				s.i++
			}
		case c == '/' && s.i+1 < len(s.src) && s.src[s.i+1] == '*':
			s.i += 2
			closed := false
			for s.i+1 < len(s.src) {
				if s.src[s.i] == '*' && s.src[s.i+1] == '/' {
					s.i += 2
					closed = true
					break
				}
				s.i++
			}
			if !closed {
				return ErrBadScreenConfig
			}
		default:
			return nil
		}
	}
	return nil
}

func (s *jsoncScanner) scanString() (string, int, int, error) {
	if s.i >= len(s.src) || s.src[s.i] != '"' {
		return "", 0, 0, ErrBadScreenConfig
	}
	start := s.i
	s.i++
	for s.i < len(s.src) {
		c := s.src[s.i]
		if c == '\\' {
			s.i += 2
			continue
		}
		if c == '"' {
			s.i++
			var value string
			if err := json.Unmarshal(s.src[start:s.i], &value); err != nil {
				return "", 0, 0, ErrBadScreenConfig
			}
			return value, start, s.i, nil
		}
		if c < 0x20 {
			return "", 0, 0, ErrBadScreenConfig
		}
		s.i++
	}
	return "", 0, 0, ErrBadScreenConfig
}

func (s *jsoncScanner) scanNumber() error {
	if s.i < len(s.src) && s.src[s.i] == '-' {
		s.i++
	}
	digits := 0
	for s.i < len(s.src) && s.src[s.i] >= '0' && s.src[s.i] <= '9' {
		s.i++
		digits++
	}
	if digits == 0 {
		return ErrBadScreenConfig
	}
	if s.i < len(s.src) && s.src[s.i] == '.' {
		s.i++
		frac := 0
		for s.i < len(s.src) && s.src[s.i] >= '0' && s.src[s.i] <= '9' {
			s.i++
			frac++
		}
		if frac == 0 {
			return ErrBadScreenConfig
		}
	}
	if s.i < len(s.src) && (s.src[s.i] == 'e' || s.src[s.i] == 'E') {
		s.i++
		if s.i < len(s.src) && (s.src[s.i] == '+' || s.src[s.i] == '-') {
			s.i++
		}
		exp := 0
		for s.i < len(s.src) && s.src[s.i] >= '0' && s.src[s.i] <= '9' {
			s.i++
			exp++
		}
		if exp == 0 {
			return ErrBadScreenConfig
		}
	}
	return nil
}

func (s *jsoncScanner) literal(word string) error {
	if !strings.HasPrefix(string(s.src[s.i:]), word) {
		return ErrBadScreenConfig
	}
	s.i += len(word)
	return nil
}

func (s *jsoncScanner) scanValue(depth int) error {
	if depth > 64 {
		return ErrBadScreenConfig
	}
	if err := s.skipSpace(); err != nil {
		return err
	}
	if s.i >= len(s.src) {
		return ErrBadScreenConfig
	}
	switch s.src[s.i] {
	case '{':
		return s.scanObject(depth)
	case '[':
		_, err := s.scanArray(depth)
		return err
	case '"':
		_, _, _, err := s.scanString()
		return err
	case 't':
		return s.literal("true")
	case 'f':
		return s.literal("false")
	case 'n':
		return s.literal("null")
	default:
		return s.scanNumber()
	}
}

func (s *jsoncScanner) scanObject(depth int) error {
	s.i++
	if err := s.skipSpace(); err != nil {
		return err
	}
	if s.i < len(s.src) && s.src[s.i] == '}' {
		s.i++
		return nil
	}
	for {
		if err := s.skipSpace(); err != nil {
			return err
		}
		if s.i < len(s.src) && s.src[s.i] == '}' {
			s.i++
			return nil
		}
		if _, _, _, err := s.scanString(); err != nil {
			return err
		}
		if err := s.skipSpace(); err != nil {
			return err
		}
		if s.i >= len(s.src) || s.src[s.i] != ':' {
			return ErrBadScreenConfig
		}
		s.i++
		if err := s.scanValue(depth + 1); err != nil {
			return err
		}
		if err := s.skipSpace(); err != nil {
			return err
		}
		if s.i >= len(s.src) {
			return ErrBadScreenConfig
		}
		switch s.src[s.i] {
		case ',':
			s.i++
		case '}':
			s.i++
			return nil
		default:
			return ErrBadScreenConfig
		}
	}
}

func (s *jsoncScanner) scanArray(depth int) (jsoncArray, error) {
	arr := jsoncArray{open: s.i, close: -1}
	if s.i >= len(s.src) || s.src[s.i] != '[' {
		return arr, ErrBadScreenConfig
	}
	s.i++
	if err := s.skipSpace(); err != nil {
		return arr, err
	}
	if s.i < len(s.src) && s.src[s.i] == ']' {
		arr.close = s.i
		s.i++
		return arr, nil
	}
	for {
		if err := s.skipSpace(); err != nil {
			return arr, err
		}
		if s.i < len(s.src) && s.src[s.i] == ']' {
			arr.close = s.i
			s.i++
			return arr, nil
		}
		start := s.i
		if err := s.scanValue(depth + 1); err != nil {
			return arr, err
		}
		arr.elems = append(arr.elems, jsoncSpan{start: start, end: s.i})
		if err := s.skipSpace(); err != nil {
			return arr, err
		}
		if s.i >= len(s.src) {
			return arr, ErrBadScreenConfig
		}
		switch s.src[s.i] {
		case ',':
			s.i++
		case ']':
			arr.close = s.i
			s.i++
			return arr, nil
		default:
			return arr, ErrBadScreenConfig
		}
	}
}

// scanJSONC reads the top-level object of a JSONC file and finds its plugin list.
func scanJSONC(src []byte) (jsoncTop, error) {
	var top jsoncTop
	s := &jsoncScanner{src: src}
	if err := s.skipSpace(); err != nil {
		return top, err
	}
	if s.i >= len(src) || src[s.i] != '{' {
		return top, ErrBadScreenConfig
	}
	top.open = s.i
	s.i++
	if err := s.skipSpace(); err != nil {
		return top, err
	}
	if s.i < len(src) && src[s.i] == '}' {
		s.i++
		if err := s.skipSpace(); err != nil {
			return top, err
		}
		if s.i != len(src) {
			return top, ErrBadScreenConfig
		}
		return top, nil
	}
	top.hasMembers = true
	for {
		if err := s.skipSpace(); err != nil {
			return top, err
		}
		if s.i < len(src) && src[s.i] == '}' {
			s.i++
			break
		}
		key, _, _, err := s.scanString()
		if err != nil {
			return top, err
		}
		if err := s.skipSpace(); err != nil {
			return top, err
		}
		if s.i >= len(src) || src[s.i] != ':' {
			return top, ErrBadScreenConfig
		}
		s.i++
		if err := s.skipSpace(); err != nil {
			return top, err
		}
		if key == "plugin" {
			if s.i >= len(src) || src[s.i] != '[' {
				return top, ErrBadScreenConfig
			}
			arr, err := s.scanArray(0)
			if err != nil {
				return top, err
			}
			top.plugin = &arr
		} else if err := s.scanValue(0); err != nil {
			return top, err
		}
		if err := s.skipSpace(); err != nil {
			return top, err
		}
		if s.i >= len(src) {
			return top, ErrBadScreenConfig
		}
		switch src[s.i] {
		case ',':
			s.i++
		case '}':
			s.i++
			goto done
		default:
			return top, ErrBadScreenConfig
		}
	}
done:
	if err := s.skipSpace(); err != nil {
		return top, err
	}
	if s.i != len(src) {
		return top, ErrBadScreenConfig
	}
	return top, nil
}

// elementEntry gives the plugin URL of an array element: a string, or the first item of a tuple.
func elementEntry(src []byte, span jsoncSpan) (string, bool) {
	s := &jsoncScanner{src: src, i: span.start}
	if s.i >= len(src) {
		return "", false
	}
	if src[s.i] == '[' {
		s.i++
		if err := s.skipSpace(); err != nil || s.i >= len(src) {
			return "", false
		}
	}
	if src[s.i] != '"' {
		return "", false
	}
	v, _, _, err := s.scanString()
	return v, err == nil
}

func screenConfigHas(cur []byte, entry string) (bool, error) {
	if len(strings.TrimSpace(string(cur))) == 0 {
		return false, nil
	}
	top, err := scanJSONC(cur)
	if err != nil {
		return false, err
	}
	if top.plugin == nil {
		return false, nil
	}
	for _, el := range top.plugin.elems {
		if v, ok := elementEntry(cur, el); ok && v == entry {
			return true, nil
		}
	}
	return false, nil
}

// screenConfigAdd adds entry to the top-level plugin array of a JSONC object.
func screenConfigAdd(cur []byte, entry string) ([]byte, error) {
	q, _ := json.Marshal(entry)
	if len(strings.TrimSpace(string(cur))) == 0 {
		return append(append([]byte(`{"plugin":[`), q...), ']', '}'), nil
	}
	top, err := scanJSONC(cur)
	if err != nil {
		return nil, err
	}
	if top.plugin != nil {
		for _, el := range top.plugin.elems {
			if v, ok := elementEntry(cur, el); ok && v == entry {
				return cur, nil
			}
		}
		insert := q
		if n := len(top.plugin.elems); n > 0 && len(commasBetween(cur, top.plugin.elems[n-1].end, top.plugin.close)) == 0 {
			insert = append([]byte{','}, q...)
		}
		pos := top.plugin.close
		out := make([]byte, 0, len(cur)+len(insert))
		out = append(out, cur[:pos]...)
		out = append(out, insert...)
		out = append(out, cur[pos:]...)
		return out, nil
	}
	prop := append([]byte(`"plugin": [`), q...)
	prop = append(prop, ']')
	if top.hasMembers {
		prop = append(prop, ',')
	}
	pos := top.open + 1
	out := make([]byte, 0, len(cur)+len(prop))
	out = append(out, cur[:pos]...)
	out = append(out, prop...)
	out = append(out, cur[pos:]...)
	return out, nil
}

// screenConfigRemove removes entry from the top-level plugin array, with one comma next to it.
func screenConfigRemove(cur []byte, entry string) ([]byte, error) {
	if len(strings.TrimSpace(string(cur))) == 0 {
		return cur, nil
	}
	top, err := scanJSONC(cur)
	if err != nil {
		return nil, err
	}
	if top.plugin == nil {
		return cur, nil
	}
	idx := -1
	for i, el := range top.plugin.elems {
		if v, ok := elementEntry(cur, el); ok && v == entry {
			idx = i
			break
		}
	}
	if idx < 0 {
		return cur, nil
	}
	el := top.plugin.elems[idx]
	var cuts []jsoncSpan
	if len(top.plugin.elems) == 1 {
		cuts = []jsoncSpan{el}
	} else if idx < len(top.plugin.elems)-1 {
		next := top.plugin.elems[idx+1].start
		commas := commasBetween(cur, el.end, next)
		if len(commas) == 0 {
			return nil, ErrBadScreenConfig
		}
		cuts = []jsoncSpan{el, {start: commas[0], end: commas[0] + 1}}
	} else {
		prev := top.plugin.elems[idx-1].end
		commas := commasBetween(cur, prev, el.start)
		if len(commas) == 0 {
			return nil, ErrBadScreenConfig
		}
		comma := commas[len(commas)-1]
		cuts = []jsoncSpan{{start: comma, end: comma + 1}, el}
	}
	if cuts[0].start > cuts[len(cuts)-1].start {
		cuts[0], cuts[len(cuts)-1] = cuts[len(cuts)-1], cuts[0]
	}
	out := make([]byte, 0, len(cur))
	pos := 0
	for _, c := range cuts {
		if c.start < pos || c.end > len(cur) || c.start > c.end {
			continue
		}
		out = append(out, cur[pos:c.start]...)
		pos = c.end
	}
	out = append(out, cur[pos:]...)
	return out, nil
}

// commasBetween gives the indexes of commas between from and to, outside comments.
func commasBetween(src []byte, from, to int) []int {
	var out []int
	for i := from; i < to && i < len(src); {
		switch {
		case src[i] == '/' && i+1 < to && src[i+1] == '/':
			i += 2
			for i < to && src[i] != '\n' {
				i++
			}
		case src[i] == '/' && i+1 < to && src[i+1] == '*':
			i += 2
			for i+1 < to && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i += 2
		case src[i] == ',':
			out = append(out, i)
			i++
		default:
			i++
		}
	}
	return out
}
