import { describe, expect, it } from 'vitest'
import type { DiffLine, FileDiff } from '../../api/wire/review'
import type { Highlighter } from '../../ui/markdownRenderer'
import source from '../../vendor/highlight.min.js?raw'
import { colorLines } from './syntax'

const hljs = new Function(`${source}; return hljs`)() as Highlighter

const colors = (path: string, ...lines: [DiffLine['kind'], string][]) => {
  const all = lines.map(([kind, text], i): DiffLine => ({ kind, old: i + 1, new: i + 1, text }))
  const diff = { repo: 'cli', path, hunks: [{ header: '', lines: all }] } as unknown as FileDiff
  const parts = colorLines(hljs, diff, path)
  return all.map((l) =>
    parts.get(l)?.map((p) => (p.look ? `${p.look.replace('hljs-', '')}:${p.text}` : p.text)),
  )
}

describe('code colors', () => {
  it.each<[string, string, [DiffLine['kind'], string][], (string[] | undefined)[]]>([
    [
      'keeps a comment over more than one line',
      'a.go',
      [
        ['ctx', '/* one'],
        ['add', ''],
        ['ctx', 'two */ return nil'],
      ],
      [['comment:/* one'], [], ['comment:two */', ' ', 'keyword:return', ' ', 'literal:nil']],
    ],
    [
      'reads the old and the new side apart',
      'a.go',
      [
        ['del', '/* old'],
        ['add', 'return'],
      ],
      [['comment:/* old'], ['keyword:return']],
    ],
    [
      'gives the text back with no entities',
      'a.go',
      [['add', `x := "<b>&amp;'"`]],
      [['x := ', `string:"<b>&amp;'"`]],
    ],
    ['knows a file by its name', 'dir/justfile', [['add', '# build']], [['comment:# build']]],
    ['has no colors for an unknown language', 'a.unknown', [['add', 'return']], [undefined]],
  ])('%s', (_, path, lines, want) => {
    expect(colors(path, ...lines)).toEqual(want)
  })
})
