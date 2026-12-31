// The colors of the code in a diff. They are decoration only: the signs stay the signal of a change.
import type { DiffLine, FileDiff } from '../../api/wire/review'
import type { Highlighter } from '../../ui/markdownRenderer'

export type Part = { text: string; look?: string } // look = a class of highlight.js

// The files that highlight.js does not know by their ending.
const LANGUAGES: Record<string, string> = {
  cfg: 'ini',
  conf: 'ini',
  dockerfile: 'bash',
  env: 'bash',
  fish: 'bash',
  jsonl: 'json',
  justfile: 'bash',
  svelte: 'xml',
  vue: 'xml',
}

function languageOf(hljs: Highlighter, path: string): string | undefined {
  const name = path.slice(path.lastIndexOf('/') + 1).toLowerCase()
  const end = name.slice(name.lastIndexOf('.') + 1)
  const language = LANGUAGES[end] ?? end
  return hljs.getLanguage(language) ? language : undefined
}

const ENTITIES: Record<string, string> = { amp: '&', lt: '<', gt: '>', quot: '"', '#x27': "'" }

const plain = (html: string): string =>
  html.replace(/&(amp|lt|gt|quot|#x27);/g, (_, name: string) => ENTITIES[name] ?? '')

// highlight.js gives HTML with only spans and five entities. A span can go over more than one line.
function linesOf(html: string): Part[][] {
  const lines: Part[][] = [[]]
  const open: string[] = []
  const write = (text: string) => {
    const look = open.at(-1)
    for (const [i, piece] of text.split('\n').entries()) {
      if (i > 0) lines.push([])
      if (piece) lines.at(-1)?.push(look ? { text: piece, look } : { text: piece })
    }
  }
  for (const [, look, text] of html.matchAll(/<span class="([^"]*)">|<\/span>|([^<]+)/g)) {
    if (look !== undefined) open.push(look)
    else if (text === undefined) open.pop()
    else write(plain(text))
  }
  return lines
}

// The colored parts of each line. A file of an unknown language has none. The old and the new side are two texts,
// so a comment that opens in a removed line does not color the lines after it.
export function colorLines(hljs: Highlighter, diff: FileDiff, path: string): Map<DiffLine, Part[]> {
  const parts = new Map<DiffLine, Part[]>()
  const language = languageOf(hljs, path)
  if (!language) return parts
  for (const { lines } of diff.hunks) {
    for (const other of ['add', 'del'] as const) {
      const side = lines.filter((l) => l.kind !== other)
      if (other === 'add' && !side.some((l) => l.kind === 'del')) continue
      const code = side.map((l) => l.text).join('\n')
      const colored = linesOf(hljs.highlight(code, { language, ignoreIllegals: true }).value)
      side.forEach((l, i) => {
        parts.set(l, colored[i] ?? [])
      })
    }
  }
  return parts
}
