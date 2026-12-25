package logbook

import (
	"regexp"
	"strings"
)

const mask = "[secret]"

// The token shapes of the Redactor of the app.
var (
	namedSecret = regexp.MustCompile(`(?i)\b(x-api-key|authorization|api[-_]?key|access[-_]?token|token|secret|password)(["']?\s*[:=]\s*["']?)(bearer\s+|basic\s+|token\s+)?[^\s"',}]+`)
	tokenShape  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,}|plane_api_[A-Za-z0-9]{12,}|xox[abpcs]-[A-Za-z0-9-]{10,})`)
)

// The other things that the log never has: a cookie, a bearer value, a user in a URL, a query string and a code
// that pairs a device.
var (
	cookie   = regexp.MustCompile(`(?i)\b((?:set-)?cookie["']?\s*[:=]\s*)[^\n]+`)
	bearer   = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/-]{16,}=*`)
	userInfo = regexp.MustCompile(`(://)[^/\s"'@]+@`)
	query    = regexp.MustCompile(`((?:[a-z][a-z0-9+.-]*://[^\s"'?]*|/[^\s"'?]*))\?[^\s"']+`)
	pairing  = regexp.MustCompile(`(?i)\b((?:invite|pairing|join)([-_ ]?code)?["']?\s*[:=]\s*["']?)[A-Za-z0-9-]{4,}`)

	secretName = regexp.MustCompile(`(?i)(^|[-_.])(token|password|passwd|secret|authorization|cookie|body|prompt|query|apikey|api[-_]key|credential|code)$`)
)

// Mask masks each named secret and each token shape of text.
func Mask(text string) string {
	text = namedSecret.ReplaceAllString(text, "${1}${2}"+mask)
	return tokenShape.ReplaceAllLiteralString(text, mask)
}

func redact(text string) string {
	if strings.Contains(text, "://") {
		text = userInfo.ReplaceAllString(text, "${1}")
	}
	if strings.Contains(text, "?") {
		text = query.ReplaceAllString(text, "${1}")
	}
	text = cookie.ReplaceAllString(text, "${1}"+mask)
	text = bearer.ReplaceAllString(text, "${1} "+mask)
	text = pairing.ReplaceAllString(text, "${1}"+mask)
	return Mask(text)
}
