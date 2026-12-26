package vendors

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

const mask = "[secret]"

// The token shapes of GitHub, OpenAI and Anthropic, Plane, Slack, and a bearer header.
var shapes = []*regexp.Regexp{ //nolint:gochecknoglobals // fixed patterns that no code changes
	regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bplane_api_[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`\bxox[abpr]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{16,}=*`),
}

// redact masks the secret and each token shape. A value shorter than 8 characters is not a secret:
// its mask breaks plain words.
func redact(s, secret string) string {
	if utf8.RuneCountInString(secret) >= 8 {
		s = strings.ReplaceAll(s, secret, mask)
	}
	for _, re := range shapes {
		s = re.ReplaceAllLiteralString(s, mask)
	}
	return s
}

// clean makes the output of a child safe to send. A cut stream loses its last (length of the token - 1) bytes,
// so no part of the token stays.
func clean(out []byte, cut bool, token string) string {
	if cut && len(token) > 1 {
		out = out[:max(0, len(out)-len(token)+1)]
	}
	return redact(strings.ToValidUTF8(string(out), "\uFFFD"), token)
}
