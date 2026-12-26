package accountimport

import (
	"slices"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/agent"
)

const fakeToken = "fake-oauth-token-QQ7788"

var harnesses = []string{"claude", "codex", "gemini"}

func parse(t *testing.T, text string) result {
	t.Helper()
	return parseScript([]byte(text), harnesses)
}

func envOf(r result) map[string]string {
	m := map[string]string{}
	for _, e := range r.Script.Env {
		m[e.Key] = e.Value
	}
	return m
}

const oauthScript = `#!/usr/bin/env bash
set -euo pipefail
export CLAUDE_CODE_OAUTH_TOKEN='` + fakeToken + `'
exec claude "$@"
`

const zaiScript = `#!/usr/bin/env bash
set -euo pipefail
export ANTHROPIC_AUTH_TOKEN='fake-zai-key-ZZ12'
export ANTHROPIC_BASE_URL='https://api.z.ai/api/anthropic'
export API_TIMEOUT_MS='3000000'
export ANTHROPIC_MODEL='glm-x'
export ANTHROPIC_DEFAULT_OPUS_MODEL='glm-x'
export ANTHROPIC_DEFAULT_SONNET_MODEL='glm-x'
export ANTHROPIC_DEFAULT_HAIKU_MODEL='glm-air'
export CLAUDE_CODE_AUTO_COMPACT_WINDOW='200000'
exec claude "$@"
`

func TestParseOAuthWrapper(t *testing.T) {
	r := parse(t, oauthScript)
	if r.Kind != wrapper || r.Script.Harness != "claude" {
		t.Fatalf("result %+v", r)
	}
	m := mapEnv("claude", r.Script.Env)
	if m.login != agent.AccountLoginOAuth || m.secretKey != "CLAUDE_CODE_OAUTH_TOKEN" || m.provider != agent.ProviderAnthropic ||
		!slices.Equal(m.secrets, []string{"CLAUDE_CODE_OAUTH_TOKEN"}) || len(m.plain) != 0 {
		t.Fatalf("mapped %+v", m)
	}
}

func TestParseZaiWrapper(t *testing.T) {
	m := mapEnv("claude", parse(t, zaiScript).Script.Env)
	if m.provider != agent.ProviderZAI || m.login != agent.AccountLoginAPIKey || m.secretKey != "ANTHROPIC_AUTH_TOKEN" ||
		m.baseURL != "https://api.z.ai/api/anthropic" {
		t.Fatalf("mapped %+v", m)
	}
	if m.models["default"] != "glm-x" || m.models["opus"] != "glm-x" || m.models["sonnet"] != "glm-x" || m.models["haiku"] != "glm-air" || len(m.models) != 4 {
		t.Errorf("models %v", m.models)
	}
	if !slices.Equal(m.plain, []string{"API_TIMEOUT_MS", "CLAUDE_CODE_AUTO_COMPACT_WINDOW"}) {
		t.Errorf("plain %v", m.plain)
	}
}

func TestParseQuotes(t *testing.T) {
	r := parse(t, "#!/bin/sh\nexport A='one two'\nexport B=\"three\"\nC=four/5\nexec claude $@\n")
	if r.Kind != wrapper {
		t.Fatalf("%+v", r)
	}
	if got := envOf(r); got["A"] != "one two" || got["B"] != "three" || got["C"] != "four/5" {
		t.Errorf("env %v", got)
	}
	for name, line := range map[string]string{"var": `export A="$HOME"`, "brace": `export A="${X}"`, "tick": "export A=\"`x`\"", "two": `export A='a' B='b'`} {
		if r := parse(t, "#!/bin/sh\n"+line+"\nexec claude \"$@\"\n"); r.Kind != unsupported {
			t.Errorf("%s: kind %v", name, r.Kind)
		}
	}
}

func TestParseSetOptionsLine(t *testing.T) {
	for _, head := range []string{"#!/usr/bin/env bash\nset -euo pipefail\n", "#!/bin/zsh\nset -e -u -o pipefail\n", "#!/bin/sh\n\n# note\nset +x\n"} {
		if r := parse(t, head+"exec claude \"$@\"\n"); r.Kind != wrapper {
			t.Errorf("%q: %+v", head, r)
		}
	}
}

func TestParseSkipsComplexScript(t *testing.T) {
	for name, body := range map[string]string{
		"if":     "if [ -f x ]; then\n  export A=1\nfi",
		"subst":  "export A=$(cat file)",
		"tick":   "export A=`cat file`",
		"source": "source ~/.env",
		"pipe":   "echo hi | tee out",
		"args":   "export A=1\nexec claude --flag \"$@\"",
	} {
		body := body
		if name != "args" {
			body += "\nexec claude \"$@\"\n"
		}
		r := parse(t, "#!/usr/bin/env bash\n"+body+"\n")
		if r.Kind != unsupported || r.Reason == "" || r.Harness != "claude" {
			t.Errorf("%s: %+v", name, r)
		}
		if strings.Contains(r.Reason, "cat") || strings.Contains(r.Reason, ".env") {
			t.Errorf("%s: the reason holds text of the script: %q", name, r.Reason)
		}
	}
}

func TestParseNotAWrapper(t *testing.T) {
	for name, text := range map[string]string{
		"python": "#!/usr/bin/env python3\nprint(1)\n",
		"noshe":  "export A=1\n",
		"binary": "#!/bin/sh\x00\n",
		"other":  "#!/bin/sh\nexport A=1\nexec node app.js \"$@\"\n",
		"noexec": "#!/bin/sh\nexport A=1\n",
		"big":    "#!/bin/sh\n" + strings.Repeat("# x\n", maxScript),
	} {
		if r := parse(t, text); r.Kind != notScript && r.Kind != notWrapper {
			t.Errorf("%s: %+v", name, r)
		}
	}
}
