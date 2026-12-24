package agents

import (
	"regexp"

	"github.com/oversire/cli/wire"
)

// placeholder is a {name} of an env value. A $ before it is a shell variable.
var placeholder = regexp.MustCompile(`(\$?)\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Env gives the env of a start: the plain rows with the placeholders filled, and the refs of the secrets. A row of a
// later def wins. values has name, KEY, key and title.
func Env(values map[string]string, defs ...wire.AgentDef) (env map[string]string, secrets map[string]wire.AgentSecretRef) {
	for _, d := range defs {
		for _, v := range d.Env {
			switch {
			case v.Secret:
				if secrets == nil {
					secrets = map[string]wire.AgentSecretRef{}
				}
				delete(env, v.Key)
				secrets[v.Key] = wire.AgentSecretRef{Agent: d.Name, Scope: wire.AgentSecretShared}
			case v.Value != nil:
				if env == nil {
					env = map[string]string{}
				}
				delete(secrets, v.Key)
				env[v.Key] = placeholder.ReplaceAllStringFunc(*v.Value, func(m string) string {
					p := placeholder.FindStringSubmatch(m)
					if val, ok := values[p[2]]; ok && p[1] == "" {
						return val
					}
					return m
				})
			}
		}
	}
	return env, secrets
}
