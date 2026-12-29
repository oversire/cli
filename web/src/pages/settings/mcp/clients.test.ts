import { describe, expect, it } from 'vitest'
import { type Client, clients } from './clients'

const url = 'http://mbp.example.ts.net:7690/v1/mcp'
const local = 'http://127.0.0.1:7690/v1/mcp'
const key = 'ovs_mcp_sample'

const snippets = (c: Client) => [...c.steps.flatMap((s) => s.code ?? []), ...(c.hand ? [c.hand.code] : [])]

describe('clients', () => {
  it.each(clients({ url, net: true }).map((c) => c.id))('%s', (id) => {
    const of = (o: Parameters<typeof clients>[0]) => snippets(clients(o).find((c) => c.id === id) as Client)
    const net = of({ url, key, net: true }).join('\n')
    const here = of({ url: local, net: false }).join('\n')
    if (id === 'claude-desktop') {
      expect(net).not.toMatch(/https?:|Authorization/)
      expect(net).toBe(here)
    } else {
      expect(net).toContain(url)
      expect(net).toMatch(new RegExp(`Authorization.*Bearer ${key}`))
      expect(here).toContain(local)
      expect(here).not.toContain('Authorization')
      expect(of({ url, net: true }).join('\n')).toContain('Bearer <key>')
    }
    for (const code of [...of({ url, key, net: true }), ...of({ url: local, net: false })]) {
      if (code.startsWith('{')) expect(() => JSON.parse(code)).not.toThrow()
    }
  })
})
