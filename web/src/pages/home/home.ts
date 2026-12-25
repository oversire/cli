// The count of what waits, and the time lanes of the agents.
import type { Event } from '../../api/wire/event'
import type { NeedsList, NeedsRow } from '../../api/wire/work'

// A row of question.list.
export type Question = {
  id: string
  key: string | null
  answerable: boolean
  askedAt: string
  items: { id: string; text: string; kind: 'single' | 'multi' | 'free' | 'approve'; options: string[] }[]
}

// The id of the question that a needs row is about.
export const questionOf = (row: NeedsRow) => (row.page.startsWith('needs/') ? row.page.slice(6) : undefined)

// The rows that wait, without the questions whose answer goes out. An item with an open question stays.
export function waiting(needs: NeedsList, questions: Question[], held: ReadonlySet<string>): number {
  const open = new Set(questions.filter((q) => !held.has(q.id)).map((q) => q.key))
  const answered = needs.rows.filter((r) => {
    const id = questionOf(r)
    return id !== undefined && held.has(id) && !open.has(r.key)
  })
  return needs.waiting - answered.length
}

const WORDS = ['One', 'Two', 'Three', 'Four', 'Five', 'Six', 'Seven', 'Eight', 'Nine', 'Ten']

export function headline(n: number): string {
  if (n <= 0) return 'No agent waits for you'
  return n === 1 ? 'One agent waits for you' : `${WORDS[n - 1] ?? n} agents wait for you`
}

type Kind = 'work' | 'wait' | 'other'
type Span = { from: number; to: number; kind: Kind }
export type Track = {
  session: string
  item?: string
  actor: string
  spans: Span[]
  state: 'needs' | 'runs' | 'idle' | 'done'
  last: number
}

// Builds the lane of one session from its rows, oldest first.
class Lane {
  private readonly spans: Span[] = []
  private kind: Kind | undefined
  private since: number
  private turn: boolean
  private item: string | undefined
  private last = 0

  constructor(
    private readonly first: Event,
    start: number,
  ) {
    // A session whose first row ends something ran before the start of the range.
    const before = /^(turn\.(ended|interrupted)|wait\.)/.test(first.kind)
    this.turn = before
    this.kind = first.kind.startsWith('wait.ended') ? 'wait' : before ? 'work' : undefined
    this.since = before ? start : Date.parse(first.at)
  }

  add(e: Event): void {
    const at = Date.parse(e.at)
    this.item ??= e.item
    this.last = at
    switch (e.kind) {
      case 'session.started':
      case 'turn.ended':
      case 'turn.interrupted':
        this.turn = false
        this.to('other', at)
        break
      case 'turn.started':
        this.turn = true
        this.to('work', at)
        break
      case 'wait.started':
        this.to(/^(question|permission|input)$/.test(String(e.payload?.reason)) ? 'wait' : 'other', at)
        break
      case 'wait.ended':
        this.to(this.turn ? 'work' : 'other', at)
        break
      case 'session.ended':
        this.to(undefined, at)
        break
    }
  }

  track(now: number): Track {
    const kind = this.kind
    this.to(kind, now)
    return {
      session: this.first.session ?? '',
      ...(this.item && { item: this.item }),
      actor: this.first.actor,
      spans: this.spans,
      state: kind === undefined ? 'done' : kind === 'wait' ? 'needs' : kind === 'work' ? 'runs' : 'idle',
      last: this.last,
    }
  }

  private to(kind: Kind | undefined, at: number): void {
    if (this.kind && at > this.since) this.spans.push({ from: this.since, to: at, kind: this.kind })
    this.kind = kind
    this.since = at
  }
}

const RANK = { needs: 0, runs: 1, idle: 2, done: 3 }

// One lane for each session of the rows. The lanes that wait for the user come first.
export function tracks(events: Event[], start: number, now: number): Track[] {
  const lanes = new Map<string, Lane>()
  for (const e of [...events].sort((a, b) => a.at.localeCompare(b.at) || a.seq - b.seq)) {
    if (!e.session) continue
    const lane = lanes.get(e.session) ?? new Lane(e, start)
    lanes.set(e.session, lane)
    lane.add(e)
  }
  return [...lanes.values()]
    .map((l) => l.track(now))
    .filter((t) => t.spans.length > 0)
    .sort((a, b) => RANK[a.state] - RANK[b.state] || b.last - a.last)
}
