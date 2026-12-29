// The steps that connect each client to the MCP server. The texts are those of the approved preview.
type Step = { text: string; code?: string }
export type Client = {
  id: string
  label: string
  info?: string
  steps: Step[]
  hand?: { file: string; code: string }
  warn?: string
}

// JSON on more than one line, with each short list on one line.
const json = (o: unknown) =>
  JSON.stringify(o, null, 2).replace(/\[\s+([^\]]*?)\s+\]/g, (all, s: string) =>
    s.length > 90 ? all : `[${s.replace(/\s*\n\s*/g, ' ')}]`,
  )

// net: the client is on another machine, so it needs the key.
export function clients({ url, key, net }: { url: string; key?: string; net: boolean }): Client[] {
  const bearer = `Bearer ${key || '<key>'}`
  const more = net ? ' \\\n ' : ''
  const flag = net ? `${more} --header "Authorization: ${bearer}"` : ''
  const headers = net ? { headers: { Authorization: bearer } } : {}
  const toml = `[mcp_servers.oversire]\nurl = "${url}"${net ? `\nhttp_headers = { Authorization = "${bearer}" }` : ''}`
  return [
    {
      id: 'claude-code',
      label: 'Claude Code',
      steps: [
        {
          text: 'Run this command in a terminal.',
          code: `claude mcp add --scope user --transport http oversire${more} ${url}${flag}`,
        },
        { text: 'Check the connection. The list shows oversire as connected.', code: 'claude mcp list' },
      ],
    },
    {
      id: 'codex',
      label: 'Codex',
      steps: [
        net
          ? { text: 'Add this to ~/.codex/config.toml.', code: toml }
          : { text: 'Run this command in a terminal.', code: `codex mcp add oversire --url ${url}` },
        { text: 'Check the list. It shows oversire as enabled.', code: 'codex mcp list' },
      ],
      ...(!net && { hand: { file: '~/.codex/config.toml', code: toml } }),
    },
    {
      id: 'opencode',
      label: 'OpenCode',
      steps: [
        {
          text: 'Run this command in a terminal.',
          code: `opencode mcp add oversire --global${more} --url ${url}${net ? ` \\\n  --header "Authorization=${bearer}"` : ''}`,
        },
        { text: 'Start OpenCode again. Then type /mcps to see the server.' },
      ],
      hand: {
        file: '~/.config/opencode/opencode.json',
        code: json({ mcp: { servers: { oversire: { type: 'remote', url, ...headers } } } }),
      },
    },
    {
      id: 'claude-desktop',
      label: 'Claude Desktop',
      info: 'Claude Desktop starts only local programs, so it uses the oversire command of its machine. The command talks to the home with the access that it has already. You need no address and no key here.',
      steps: [
        {
          text: 'Find the path of the oversire command. On a machine that is not the home, connect the command to the home first (oversire client pair).',
          code: 'command -v oversire',
        },
        {
          text: 'Open Settings, then Developer, then Edit Config. Add this to claude_desktop_config.json, with that path.',
          code: json({ mcpServers: { oversire: { command: '/usr/local/bin/oversire', args: ['mcp'] } } }),
        },
        { text: 'Quit Claude Desktop and open it again.' },
      ],
      warn: 'Do not add the address as a custom connector. The servers of Anthropic open a connector, and they are not in your tailnet.',
    },
    {
      id: 'cursor',
      label: 'Cursor',
      steps: [
        {
          text: 'Add this to ~/.cursor/mcp.json.',
          code: json({ mcpServers: { oversire: { url, ...headers } } }),
        },
        {
          text: 'Open the MCP page in the settings of Cursor and approve oversire. For the Cursor CLI, run this command.',
          code: 'cursor-agent mcp enable oversire',
        },
      ],
    },
    {
      id: 'vscode',
      label: 'VS Code',
      steps: [
        {
          text: 'Run this command in a terminal.',
          code: `code --add-mcp '${JSON.stringify({ name: 'oversire', type: 'http', url, ...headers })}'`,
        },
      ],
      hand: {
        file: 'the file that the command "MCP: Open User Configuration" opens',
        code: json({ servers: { oversire: { type: 'http', url, ...headers } } }),
      },
    },
    {
      id: 'gemini',
      label: 'Gemini CLI',
      steps: [
        {
          text: 'Run this command in a terminal.',
          code: `gemini mcp add --scope user --transport http oversire${more} ${url}${flag}`,
        },
        { text: 'Check the connection.', code: 'gemini mcp list' },
      ],
      hand: {
        file: '~/.gemini/settings.json',
        code: json({ mcpServers: { oversire: { httpUrl: url, ...headers } } }),
      },
    },
    {
      id: 'other',
      label: 'Other',
      steps: [
        {
          text: net
            ? 'Use these values. The client must run on a machine of your tailnet.'
            : 'Use these values. The client must run on this machine.',
          code: `Name:       oversire\nTransport:  Streamable HTTP\nURL:        ${url}\n${net ? `Header:     Authorization: ${bearer}` : 'Sign-in:    none'}`,
        },
        {
          text: 'Most clients read this form.',
          code: json({ mcpServers: { oversire: { type: 'http', url, ...headers } } }),
        },
      ],
    },
  ]
}
