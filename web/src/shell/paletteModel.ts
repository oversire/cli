// The lists of the palette: what the sources give, and the order of the rows.
import type { IconName } from '../ui/Icon'
import { fold, hasWords, rank } from './keys'
import type { PaletteItem, PaletteSource } from './registry'

export type PaletteRow = {
  id: string
  title: string
  group: string
  icon?: IconName | undefined
  key?: string | undefined
  keys?: string | undefined
  state?: string | undefined
  words?: string | undefined
  run(): void
}

const MAX = 50
const WAIT_MS = 120 // after the last key press

type Lister = Extract<PaletteSource, { items: unknown }>
type Finder = Extract<PaletteSource, { find: unknown }>
type Answer = PaletteRow[] | 'failed'

export type PaletteView = {
  rows: PaletteRow[]
  busy: boolean // an answer is not here yet
  moving: boolean // an answer can still change the first row
  failed: string[] // the groups whose search failed
}

const text = (r: PaletteRow) => [r.title, r.key, r.words].filter(Boolean).join(' ')

// The key that the words name: "eng-1", "eng 1" and "1 eng" are ENG-1.
function keyOf(query: string): string {
  const words = query.toUpperCase().split(/\s+/).join(' ')
  const found = /^(?:([A-Z][A-Z0-9]*)[- ](\d+)|(\d+) ([A-Z][A-Z0-9]*))$/.exec(words)
  return found ? `${found[1] ?? found[4]}-${found[2] ?? found[3]}` : words
}

// PaletteSearch reads each list one time, and calls each `find` again for each new query.
export class PaletteSearch {
  private query = ''
  private readonly open = new AbortController()
  private asked: AbortController | undefined
  private timer: ReturnType<typeof setTimeout> | undefined
  private readonly listers: Lister[]
  private readonly finders: Finder[]
  private readonly lists = new Map<Lister, Answer>()
  private readonly answers = new Map<Finder, { query: string; answer: Answer }>()

  constructor(
    sources: PaletteSource[],
    private readonly go: (to: string) => void,
    private readonly changed: () => void,
  ) {
    this.listers = sources.filter((s): s is Lister => 'items' in s)
    this.finders = sources.filter((s): s is Finder => 'find' in s)
    for (const source of this.listers) {
      this.read(source.group, source.items(this.open.signal), this.open.signal, (a) =>
        this.lists.set(source, a),
      )
    }
  }

  ask(typed: string): void {
    const query = typed.trim()
    if (query === this.query) return
    this.query = query
    this.drop()
    if (!query) return
    this.timer = setTimeout(() => {
      this.asked = new AbortController()
      const { signal } = this.asked
      for (const source of this.finders) {
        this.read(source.group, source.find(query, signal), signal, (answer) =>
          this.answers.set(source, { query, answer }),
        )
      }
    }, WAIT_MS)
  }

  stop(): void {
    this.open.abort()
    this.drop()
  }

  // The exact key, `head` (commands and pages), what has exactly this name, the tickets and then the lists that
  // show the words, and last what matches in the text of a ticket or nearly.
  view(head: PaletteRow[][]): PaletteView {
    const query = this.query
    const rows = head.flatMap((group) => rank(query, group, text))
    if (!query) return { rows: rows.slice(0, MAX), busy: false, moving: false, failed: [] }
    const failed: string[] = []
    let busy = false
    const found = this.finders.flatMap((source) => {
      const last = this.answers.get(source)
      const current = last?.query === query
      busy ||= !current
      if (!last || last.answer === 'failed') {
        if (current) failed.push(source.group)
        return []
      }
      // The daemon orders these rows and also matches the text of a ticket. Until it answers the new query,
      // a row stays only when its title or key matches.
      return current ? last.answer : last.answer.filter((r) => hasWords(query, r.title, r.key))
    })
    const listed = this.listers.flatMap((source) => {
      const answer = this.lists.get(source)
      busy ||= !answer
      if (answer === 'failed') failed.push(source.group)
      return Array.isArray(answer) ? answer : []
    })
    const ranked = rank(query, listed, text)
    const name = fold(query)
    const named = ranked.filter((r) => fold(r.title.split(' · ')[0] ?? '') === name)
    const key = keyOf(query)
    // A key has a digit. The key of a row of the settings is the title of its page.
    const exact = /\d/.test(key) ? [...found, ...ranked].find((r) => r.key?.toUpperCase() === key) : undefined
    const shown = found.filter((r) => hasWords(query, r.title, r.key))
    const listedWords = ranked.filter((r) => hasWords(query, text(r)))
    const all = [...(exact ? [exact] : []), ...rows, ...named, ...shown, ...listedWords, ...found, ...ranked]
    // Only an exact key goes before a command or a page, and each key has a digit.
    const moving = busy && (!rows[0] || all[0] !== rows[0] || /\d/.test(query))
    return { rows: [...new Map(all.map((r) => [r.id, r])).values()].slice(0, MAX), busy, moving, failed }
  }

  private drop(): void {
    clearTimeout(this.timer)
    this.asked?.abort()
  }

  // Keeps the answer of a source, but not after an abort: an old answer never replaces a new one.
  private read(
    group: string,
    items: Promise<PaletteItem[]>,
    signal: AbortSignal,
    keep: (answer: Answer) => void,
  ): void {
    const done = (answer: Answer) => {
      if (signal.aborted) return
      keep(answer)
      this.changed()
    }
    items.then(
      (list) => done(list.map((i) => ({ ...i, id: `${group}:${i.id}`, group, run: () => this.go(i.to) }))),
      () => done('failed'),
    )
  }
}
