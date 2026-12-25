import { describe, expect, it } from 'vitest'
import type { ProjectTrackerSettings } from '../../../api/wire/project-look'
import type { TestMapSuite } from '../../../api/wire/test-map'
import {
  draftFields,
  edit,
  editFeature,
  iconChoices,
  linkSuggestions,
  projectValues,
  trackerSections,
} from './model'
import { fromDraft, linkedRepos, problem, suiteDiff, toDraft, withUnmapped } from './testmap'

const saved: ProjectTrackerSettings = {
  project: 'APP',
  name: 'App',
  editable: ['name', 'features'],
  statuses: [],
  labels: [],
  priorities: [],
  members: [{ person: { id: 'u1', name: 'Ada' } }],
  features: { cycles: true },
  readOnlyFeatures: [],
}

const go: TestMapSuite = {
  id: 'go:.',
  kind: 'go',
  root: '.',
  rules: [{ glob: 'docs/**', target: 'none' }],
}

describe('project settings', () => {
  it('shows a tracker section only when the adapter gives it', () => {
    expect(trackerSections(undefined)).toEqual(['general'])
    expect(trackerSections(saved)).toEqual(['general', 'members', 'features'])
    expect(trackerSections({ ...saved, editable: ['labels'] })).toContain('labels')
  })

  it.each([
    ['a key of an entry', { settings: { APP: {} } }, false, { 'settings.APP.foldSubitems': false }],
    ['a new entry', {}, false, { 'settings.APP': { foldSubitems: false } }],
    ['a removal with no entry', {}, null, {}],
  ])('writes %s', (_, value, v, want) => {
    expect(projectValues(value, 'APP', ['foldSubitems'], v)).toEqual(want)
  })

  it('suggests the missing repos and the repos with the name of the project', () => {
    const repos = ['acme/app', 'acme/app-web', 'acme/other', 'acme/myapp']
    expect(linkSuggestions({ identifier: 'APP', name: 'App' }, repos, ['acme/app'], ['acme/lib'])).toEqual([
      'acme/lib',
      'acme/app-web',
    ])
  })

  it('offers the icon sources of the links and keeps the current one', () => {
    const got = iconChoices(['acme/app'], { upload: false, tracker: 'Plane', current: 'org:old' })
    expect(got.map((o) => o.value)).toEqual([
      'auto',
      'tracker',
      'repo:acme/app',
      'org:acme',
      'letter',
      'org:old',
    ])
  })

  it('keeps only the tracker values that are not the saved ones', () => {
    let draft = edit({}, saved, 'name', 'New')
    draft = edit(draft, saved, 'lead', 'u1')
    draft = editFeature(draft, saved, 'cycles', false)
    expect(draft).toEqual({ name: 'New', lead: 'u1', features: { cycles: false } })
    expect(draftFields(draft)).toBe('features, name, project lead')
    draft = editFeature(edit(edit(draft, saved, 'name', 'App'), saved, 'lead', null), saved, 'cycles', true)
    expect(draft).toEqual({})
  })
})

describe('test map', () => {
  it('gives the repos of the links and of the maps of a linked organization', () => {
    expect(linkedRepos(['acme/app', 'org'], ['org/b', 'org/a', 'else/c'])).toEqual([
      'acme/app',
      'org/a',
      'org/b',
    ])
  })

  it('edits the suites without a change of their content', () => {
    const suites: TestMapSuite[] = [
      { id: 'manual:.', kind: 'manual', root: '.', units: [{ name: 'a', globs: ['x/**', 'y/**'] }] },
      go,
    ]
    expect(fromDraft(toDraft(suites))).toEqual(suites)
  })

  it.each([
    [[{ name: '', globs: ['a'] }], [], 'Each unit needs a name.'],
    [[{ name: 'a', globs: [] }], [], 'The unit a needs at least one glob.'],
    [[], [{ glob: '', target: 'all' as const }], 'Each rule needs a glob.'],
    [[], [{ glob: 'x', target: 'units' as const }], 'The rule x needs at least one unit.'],
    [[], [{ glob: 'x', target: 'all' as const }], undefined],
  ])('finds the problem of a suite', (units, rules, want) => {
    expect(problem([{ id: 's', kind: 'manual', root: '.', units, rules }])).toBe(want)
  })

  it('shows the difference of a draft', () => {
    const next = { ...go, rules: [{ glob: 'docs/**', target: 'all' as const }] }
    expect(suiteDiff([go], [next])).toEqual([
      { sign: '−', text: 'rule docs/** → No tests' },
      { sign: '+', text: 'rule docs/** → All tests' },
    ])
  })

  it('adds a rule for each unmapped folder', () => {
    const view = {
      repo: 'acme/app',
      revision: 1,
      state: 'active' as const,
      suites: [],
      updatedAt: '2026-01-01T00:00:00Z',
      unmapped: { files: 2, dirs: [{ dir: 'tools', files: 2 }] },
    }
    expect(withUnmapped(view, 'none')).toEqual([
      {
        id: 'manual:.',
        kind: 'manual',
        root: '.',
        rules: [{ glob: 'tools/**', target: 'none', source: 'user' }],
      },
    ])
  })
})
