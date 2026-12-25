import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'preact/hooks'
import { errorText } from '../api/client'
import { useKeys } from '../shell/registry'
import { Icon } from './Icon'
import { IconButton } from './IconButton'
import { visibleRange } from './layout'
import { filterLines, type LogLine, markHits, type Reader, scrolled, unseen } from './log'
import { StatusGlyph, type StatusKind } from './StatusGlyph'
import { TextInput } from './TextInput'
import { toast } from './toast'

const LINE = 19 // px, the same as .log
const MANY = 2000 // more lines: only the visible ones are in the page

const GLYPH: Partial<Record<NonNullable<LogLine['kind']>, [StatusKind, string]>> = {
  ok: ['pass', 'OK'],
  err: ['fail', 'Error'],
  ask: ['you', 'Question'],
}

// A page on plain HTTP has no navigator.clipboard.
export async function copy(text: string): Promise<void> {
  if (navigator.clipboard) return navigator.clipboard.writeText(text)
  const area = document.createElement('textarea')
  area.value = text
  document.body.append(area)
  area.select()
  const done = document.execCommand('copy')
  area.remove()
  if (!done) throw new Error('The browser did not copy the text.')
}

async function copyLines(lines: LogLine[]): Promise<void> {
  try {
    await copy(lines.map((l) => l.text).join('\n'))
    toast({ title: 'The log is copied', body: `${lines.length} lines`, state: 'pass' })
  } catch (err) {
    toast({ title: 'The log is not copied', body: errorText(err), state: 'fail' })
  }
}

type LineProps = { line: LogLine; number: number; query: string; at: boolean }

function Line({ line, number, query, at }: LineProps) {
  const glyph = line.kind && GLYPH[line.kind]
  return (
    <div class={`l${line.kind ? ` k-${line.kind}` : ''}${at ? ' at' : ''}`} data-line={line.id}>
      <span class="no">
        {line.time === undefined ? number : new Date(line.time).toLocaleTimeString([], { hour12: false })}
        <span class="log-kind">{glyph && <StatusGlyph state={glyph[0]} label={glyph[1]} />}</span>
      </span>
      <span>
        {markHits(line.text, query).map((p, i) => (p.hit ? <mark key={i}>{p.text}</mark> : p.text))}
      </span>
    </div>
  )
}

type Props = {
  label: string
  lines: LogLine[]
  live?: boolean // new lines come. The view follows them until the reader scrolls up
  unit?: string | undefined // show only the lines of this unit
  onClearUnit?(): void
  goto?: { id: string } | undefined // scroll to this line. A new object scrolls again
}

// The reader of the log: it follows the end, and it keeps its place while new lines arrive.
function useReader(lines: LogLine[], live: boolean) {
  const box = useRef<HTMLDivElement>(null)
  const [reader, setReader] = useState<Reader>({ follow: live })
  const [view, setView] = useState({ top: 0, height: 0 })
  const lastTop = useRef(0)
  const last = useRef<string | undefined>(undefined)
  last.current = lines.at(-1)?.id
  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    if (reader.follow) el.scrollTop = el.scrollHeight
    lastTop.current = el.scrollTop
    if (view.height !== el.clientHeight) setView({ top: el.scrollTop, height: el.clientHeight })
  })
  const onScroll = () => {
    const el = box.current
    if (!el) return
    const at = { top: el.scrollTop, lastTop: lastTop.current, height: el.clientHeight, full: el.scrollHeight }
    lastTop.current = at.top
    if (live) setReader((r) => scrolled(r, at, last.current))
    setView({ top: at.top, height: at.height })
  }
  const toggle = () => setReader((r) => (r.follow ? { follow: false, mark: last.current } : { follow: true }))
  const jump = () => {
    setReader({ follow: true })
    box.current?.focus()
  }
  const stop = () => setReader({ follow: false, mark: last.current })
  return { box, reader, view, onScroll, toggle, jump, stop }
}

export function LogView({ label, lines, live = false, unit, onClearUnit, goto }: Props) {
  const [query, setQuery] = useState('')
  const [errors, setErrors] = useState(false)
  const { box, reader, view, onScroll, toggle, jump, stop } = useReader(lines, live)
  const [marked, setMarked] = useState<{ id: string }>()
  useEffect(() => {
    if (!goto) return
    setQuery('')
    setErrors(false)
    stop()
    setMarked(goto)
  }, [goto])
  useKeys(
    useMemo(
      () => [
        { id: 'log.errors', title: 'Errors only', keys: 'e', run: () => setErrors((v) => !v) },
        ...(live ? [{ id: 'log.follow', title: 'Follow the log', keys: 'f', run: toggle }] : []),
      ],
      [live],
    ),
  )
  const numbers = useMemo(() => new Map(lines.map((l, i) => [l.id, i + 1])), [lines])
  const shown = filterLines(lines, { errors, unit, query })
  // A log that was never live has no new line.
  const fresh = live || reader.mark ? unseen(lines, shown, reader) : 0
  const many = shown.length > MANY
  // While it follows, the range is at the end, before the scroll event tells it.
  const top = reader.follow ? shown.length * LINE - view.height : view.top
  const range = many
    ? visibleRange(top, view.height, LINE, shown.length, 20)
    : { start: 0, end: shown.length }
  const timed = lines.some((l) => l.time !== undefined)
  // It runs after the filters are clear, so the line is in the list.
  useLayoutEffect(() => {
    const el = box.current
    const at = marked ? shown.findIndex((l) => l.id === marked.id) : -1
    if (!el || at < 0) return
    const line = el.querySelector<HTMLElement>(`[data-line="${CSS.escape(marked?.id ?? '')}"]`)
    const top = many || !line ? at * LINE : line.offsetTop - el.offsetTop
    el.scrollTop = top - el.clientHeight / 2
    el.focus({ preventScroll: true })
    el.scrollIntoView({ block: 'nearest' })
  }, [marked])
  return (
    <div class="logw">
      <div class="f logbar">
        <TextInput
          type="search"
          aria-label="Search the log"
          placeholder="Search the log"
          value={query}
          onInput={(e) => setQuery(e.currentTarget.value)}
        />
        <button type="button" class="chip" aria-pressed={errors} onClick={() => setErrors(!errors)}>
          Errors only
        </button>
        {unit && (
          <button
            type="button"
            class="chip"
            aria-pressed="true"
            aria-label={`Only ${unit}. Remove the filter`}
            onClick={onClearUnit}
          >
            {unit}
            <Icon name="x" />
          </button>
        )}
        <span class="grow" />
        {live && (
          <button type="button" class="chip" aria-pressed={reader.follow} onClick={toggle}>
            Follow
          </button>
        )}
        <IconButton small icon="copy" label="Copy the log" onClick={() => void copyLines(shown)} />
      </div>
      <div class="logbox">
        <div
          ref={box}
          class={`log${many ? ' virt' : ''}${timed ? ' timed' : ''}`}
          role="log"
          aria-live="off"
          aria-label={label}
          // biome-ignore lint/a11y/noNoninteractiveTabindex: a keyboard user must be able to scroll the log
          tabIndex={0}
          onScroll={onScroll}
        >
          <div style={{ height: `${range.start * LINE}px` }} />
          {shown.slice(range.start, range.end).map((l) => (
            <Line
              key={l.id}
              line={l}
              number={numbers.get(l.id) ?? 0}
              query={query}
              at={l.id === marked?.id}
            />
          ))}
          <div style={{ height: `${(shown.length - range.end) * LINE}px` }} />
          {shown.length === 0 && (
            <p class="empty">{lines.length ? 'No line for this filter.' : 'No output yet.'}</p>
          )}
        </div>
        {fresh > 0 && (
          <button type="button" class="pill" onClick={jump}>
            <Icon name="down" />
            {fresh === 1 ? '1 new line' : `${fresh} new lines`}
          </button>
        )}
      </div>
    </div>
  )
}
