package questions

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/oversire/cli/internal/session/digest"
)

// Searcher finds the transcript files of Claude sessions in a folder by words (orca search).
type Searcher interface {
	Search(ctx context.Context, cwd, words string) ([]string, error)
}

// Files reads the Claude transcripts under a projects folder, normally ~/.claude/projects. It implements Transcripts.
type Files struct {
	projects string
	claude   *digest.TranscriptReader
	search   Searcher
}

// NewFiles: search can be nil. Then Find gives only the newest file of the folder.
func NewFiles(projects string, search Searcher) *Files {
	return &Files{projects: projects, claude: digest.NewTranscriptReader(agentwire.Claude, filepath.Dir(projects)), search: search}
}

// Tail gives the last n bytes of the file. The first line can be cut; the readers skip it.
func (f *Files) Tail(path string, n int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if off := st.Size() - int64(n); off > 0 {
		if _, err := file.Seek(off, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(file, int64(n)))
}

// Find gives the file of the harness session, the newest transcript in the project folder of cwd, then the files where the search finds the words.
// Many sessions can run in one folder, so the newest file can be of another session.
// The search does not read the tool calls, thus it finds a question only when other text has its words.
func (f *Files) Find(ctx context.Context, cwd, session, words string) ([]string, error) {
	var out []string
	if p := f.findSession(session); p != "" {
		out = append(out, p)
	}
	if newest := f.newest(cwd); newest != "" {
		out = append(out, newest)
	}
	query := strings.Join(firstN(strings.FieldsFunc(words, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), 10), " ")
	if f.search == nil || query == "" {
		return out, nil
	}
	hits, err := f.search.Search(ctx, cwd, query)
	return append(out, hits...), err
}

// findSession gives the transcript of session: the path of a file, the transcript reader's match,
// else a match under a projects folder that is not below a home named as agent-wire expects.
func (f *Files) findSession(session string) string {
	if st, err := os.Stat(session); err == nil && st.Mode().IsRegular() {
		return session
	}
	if session == "" || strings.ContainsAny(session, `/\*?[`) {
		return ""
	}
	if p, err := f.claude.Find(session); err == nil {
		return p
	}
	hits, _ := filepath.Glob(filepath.Join(f.projects, "*", session+".jsonl"))
	best, bestTime := "", int64(0)
	for _, h := range hits {
		st, err := os.Stat(h)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if t := st.ModTime().UnixNano(); best == "" || t > bestTime {
			best, bestTime = h, t
		}
	}
	return best
}

func (f *Files) newest(cwd string) string {
	paths, _ := filepath.Glob(filepath.Join(f.projects, ProjectDir(cwd), "*.jsonl"))
	best, at := "", int64(0)
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil && st.ModTime().UnixNano() > at {
			best, at = p, st.ModTime().UnixNano()
		}
	}
	return best
}

// ProjectDir is the folder name that Claude Code gives to the transcripts of cwd: each character that is not a letter, a digit or "-" becomes "-".
func ProjectDir(cwd string) string {
	return strings.Map(func(r rune) rune {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-') {
			return r
		}
		return '-'
	}, cwd)
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
