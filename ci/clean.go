package ci

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const logLineCap = 220

// logNoise is a time stamp at the start of a line, or a color code, also with a lost escape character.
var logNoise = regexp.MustCompile(`^\d{4}-\d\d-\d\dT[\d:.]+Z ?|\x1b?\[[0-9;]*m`)

// CleanLog gives the last lines of a raw job log, without time stamps, color codes, group markers and empty lines.
func CleanLog(raw string, lines int) []string {
	out := []string{}
	for _, l := range strings.Split(raw, "\n") {
		l = logNoise.ReplaceAllString(strings.Trim(l, "\r"), "")
		if strings.HasPrefix(l, "##[group]") || strings.HasPrefix(l, "##[endgroup]") || strings.TrimSpace(l) == "" {
			continue
		}
		if utf8.RuneCountInString(l) > logLineCap {
			l = string([]rune(l)[:logLineCap]) + "…"
		}
		out = append(out, l)
	}
	return out[max(0, len(out)-max(0, lines)):]
}
