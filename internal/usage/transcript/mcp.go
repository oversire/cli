package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// MCPKinds tells which MCP servers of Claude Code are on another host. The maps hold true for a remote server
// and false for a local one.
type MCPKinds struct {
	remote   map[string]bool
	projects map[string]map[string]bool
	// files caches the .mcp.json of each git root, and roots the git root of each cwd, for one scan.
	files map[string]map[string]bool
	roots map[string]string
}

type mcpServers struct {
	MCPServers map[string]struct {
		Type    string `json:"type"`
		URL     string `json:"url"`
		Command string `json:"command"`
	} `json:"mcpServers"`
}

func (s mcpServers) kinds() map[string]bool {
	out := make(map[string]bool, len(s.MCPServers))
	for name, v := range s.MCPServers {
		out[name] = v.Type == "http" || v.Type == "sse" || (v.Type != "stdio" && v.Command == "" && v.URL != "")
	}
	return out
}

// LoadMCPKinds reads the user servers and the project servers of ~/.claude.json. A missing or bad file gives no server.
func LoadMCPKinds(claudeJSON string) MCPKinds {
	m := MCPKinds{}
	if claudeJSON == "" {
		return m
	}
	b, err := os.ReadFile(claudeJSON)
	if err != nil {
		return m
	}
	var doc struct {
		mcpServers
		Projects map[string]mcpServers `json:"projects"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return m
	}
	m.remote = doc.kinds()
	m.projects = map[string]map[string]bool{}
	for p, s := range doc.Projects {
		if len(s.MCPServers) > 0 {
			m.projects[filepath.Clean(p)] = s.kinds()
		}
	}
	return m
}

// Remote tells if the server of a call in cwd is remote. The order: the project entry of ~/.claude.json for cwd
// or its nearest parent, then .mcp.json at the git root of cwd, then the user entry. An unknown server is local.
func (m *MCPKinds) Remote(server, cwd string) bool {
	if cwd != "" {
		for d := filepath.Clean(cwd); ; d = filepath.Dir(d) {
			if r, ok := m.projects[d][server]; ok {
				return r
			}
			if p := filepath.Dir(d); p == d {
				break
			}
		}
		if r, ok := m.projectFile(cwd)[server]; ok {
			return r
		}
	}
	return m.remote[server]
}

func (m *MCPKinds) projectFile(cwd string) map[string]bool {
	if m.roots == nil {
		m.roots, m.files = map[string]string{}, map[string]map[string]bool{}
	}
	root, ok := m.roots[cwd]
	if !ok {
		root = gitRoot(cwd)
		m.roots[cwd] = root
	}
	if root == "" {
		return nil
	}
	if k, ok := m.files[root]; ok {
		return k
	}
	var s mcpServers
	var k map[string]bool
	if b, err := os.ReadFile(filepath.Join(root, ".mcp.json")); err == nil && json.Unmarshal(b, &s) == nil {
		k = s.kinds()
	}
	m.files[root] = k
	return k
}

// gitRoot gives the nearest folder of dir with a .git entry, or "".
func gitRoot(dir string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if p := filepath.Dir(d); p == d {
			return ""
		}
	}
}
