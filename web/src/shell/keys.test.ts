import { describe, expect, it } from 'vitest'
import { formatKeys, hasWords, KeyReader, matchKeys, rank } from './keys'

function press(
  key: string,
  mods: Partial<Record<'ctrlKey' | 'metaKey' | 'altKey' | 'shiftKey', boolean>> = {},
) {
  return { key, code: '', ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...mods }
}

const commands = [
  { id: 'search', keys: 'Mod+k /' },
  { id: 'new', keys: 'n' },
  { id: 'home', keys: 'g h' },
  { id: 'work', keys: 'g w' },
  { id: 'help', keys: '?' },
]
const free = { editable: false, layer: false }

describe('KeyReader', () => {
  let time = 0
  const reader = () => new KeyReader(false, () => (time += 10))
  const id = (r: ReturnType<KeyReader['read']>) => (typeof r === 'object' ? (r as { id: string }).id : r)

  it.each([
    ['a single key', [press('n')], ['new']],
    ['each spec of a command', [press('k', { ctrlKey: true }), press('/')], ['search', 'search']],
    ['a shifted character', [press('?', { shiftKey: true })], ['help']],
    ['a two-key sequence', [press('g'), press('w')], ['wait', 'work']],
    ['a sequence after a wrong key', [press('g'), press('n'), press('h')], ['wait', 'new', undefined]],
    ['a key that no command has', [press('x')], [undefined]],
    ['a modifier inside a sequence', [press('g'), press('Shift'), press('h')], ['wait', undefined, 'home']],
  ])('reads %s', (_, keys, want) => {
    const r = reader()
    expect(keys.map((k) => id(r.read(k, commands, free)))).toEqual(want)
  })

  it('ends a sequence after 1 s', () => {
    let now = 5000
    const r = new KeyReader(false, () => now)
    r.read(press('g'), commands, free)
    now += 1000
    expect(r.read(press('h'), commands, free)).toBeUndefined()
  })

  it('runs no one-letter key in a field, and nothing under a layer', () => {
    const r = reader()
    const field = { editable: true, layer: false }
    expect([press('n'), press('/'), press('g'), press('h')].map((k) => r.read(k, commands, field))).toEqual([
      undefined,
      undefined,
      undefined,
      undefined,
    ])
    expect(id(r.read(press('k', { ctrlKey: true }), commands, field))).toBe('search')
    expect(r.read(press('k', { ctrlKey: true }), commands, { editable: false, layer: true })).toBeUndefined()
  })
})

it('matches Mod for each platform and formats the keys', () => {
  expect(matchKeys(press('k', { metaKey: true }), 'Mod+k', true)).toBe(true)
  expect(matchKeys(press('k', { metaKey: true }), 'Mod+k', false)).toBe(false)
  expect([formatKeys('Mod+k /', true), formatKeys('Mod+k', false), formatKeys('g h', true)]).toEqual([
    '⌘K or /',
    'Ctrl+K',
    'G then H',
  ])
})

it('ranks a prefix, then a word start, then a substring', () => {
  expect(rank('re', ['pre', 'the review', 'refresh', 'none'], (s) => s)).toEqual([
    'refresh',
    'the review',
    'pre',
  ])
})

it.each([
  ['1522 trebi', ['TREBI-1522']],
  ['map epic', ['Epic map', 'The map of the épic']],
  ['epic map', ['Epic map', 'The map of the épic']],
  ['cafe', ['Café']],
  ['zzzz', []],
])('ranks "%s" with words in any order and no accents', (query, want) => {
  const list = ['TREBI-1522', 'TREBI-152', 'Epic map', 'The map of the épic', 'Café']
  expect(rank(query, list, (s) => s)).toEqual(want)
})

it('has the words in any of the texts', () => {
  expect(hasWords('map trebi', 'The map', undefined, 'TREBI-1')).toBe(true)
  expect(hasWords('map sling', 'The map', 'TREBI-1')).toBe(false)
  expect(hasWords('  ', 'x')).toBe(true)
})
