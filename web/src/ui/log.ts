// The filters of a log, and the place of its reader.
export type LogLine = {
  id: string
  time?: number | undefined // epoch milliseconds
  text: string
  kind?: 'cmd' | 'ok' | 'err' | 'ask' | 'note' | undefined
  unit?: string | undefined
}
export type LogFilter = { errors: boolean; unit?: string | undefined; query: string }

export function filterLines(lines: LogLine[], { errors, unit, query }: LogFilter): LogLine[] {
  const q = query.toLowerCase()
  return lines.filter(
    (l) =>
      (!errors || l.kind === 'err') && (!unit || l.unit === unit) && (!q || l.text.toLowerCase().includes(q)),
  )
}

// The parts of a text, with the hits of the search marked.
export function markHits(text: string, query: string): { text: string; hit: boolean }[] {
  const q = query.toLowerCase()
  const low = text.toLowerCase()
  const out: { text: string; hit: boolean }[] = []
  let from = 0
  for (let at = low.indexOf(q); q && at >= 0; at = low.indexOf(q, from)) {
    out.push({ text: text.slice(from, at), hit: false }, { text: text.slice(at, at + q.length), hit: true })
    from = at + q.length
  }
  out.push({ text: text.slice(from), hit: false })
  return out.filter((p) => p.text)
}

// follow: the view stays at the end. mark: the last line when Follow stopped.
export type Reader = { follow: boolean; mark?: string | undefined }
type View = { top: number; lastTop: number; height: number; full: number }

const AT_END = 24 // px

// A scroll up stops Follow. A scroll to the end starts it again. New lines alone change nothing.
export function scrolled(reader: Reader, view: View, last: string | undefined): Reader {
  if (view.full - view.top - view.height < AT_END) return reader.follow ? reader : { follow: true }
  if (reader.follow && view.top < view.lastTop) return { follow: false, mark: last }
  return reader
}

// The count of the lines of shown that came after Follow stopped.
export function unseen(lines: LogLine[], shown: LogLine[], reader: Reader): number {
  if (reader.follow) return 0
  const after = new Set(lines.slice(lines.findIndex((l) => l.id === reader.mark) + 1).map((l) => l.id))
  return shown.filter((l) => after.has(l.id)).length
}
