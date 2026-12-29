import { describe, expect, it } from 'vitest'
import { matchRoute } from '../../../shell/router'
import { SETTINGS_PATHS } from './routes'

describe('settings paths', () => {
  it.each([
    ['settings', 'settings/general'],
    ['settings/general', 'general'],
    ['Settings/Machines', 'machines'],
    ['settings/projects', 'projects'],
    ['settings/projects/other', 'projects'],
    ['settings/logs/errors', 'logs'],
    ['settings/mcp/codex', 'mcp'],
    ['settings/notifications', 'settings/alerts'],
    ['settings/projects/repos', 'settings/repos'],
    ['settings/projects/linking', 'settings/projects'],
    ['settings/agents', 'agents'],
    ['settings/agents/approvals', 'settings/approvals'],
    ['settings/agents/prices', 'settings/prices'],
    ['settings/agents/accounts', 'settings/accounts'],
    ['settings/agents/pacing', 'settings/accounts'],
    ['settings/agents/queue', 'settings/runbooks'],
    ['settings/nothing', undefined],
  ])('%s', (path, to) => {
    const route = matchRoute(SETTINGS_PATHS, path)?.route
    expect(route && ('page' in route ? route.page.id : route.redirect)).toBe(to)
  })
})
