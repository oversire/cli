import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { get, send } from '../../../api/client'
import { useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { LogsPage } from '../../../api/wire/logs'
import type { Problem, ProblemsPage } from '../../../api/wire/problem'
import type { RouteProps } from '../../../shell/registry'
import { setQuery } from '../../../shell/router'
import { announce } from '../../../ui/announce'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Link } from '../../../ui/Link'
import { Loaded } from '../../../ui/Loaded'
import { copy } from '../../../ui/LogView'
import { OpenIn } from '../../../ui/OpenIn'
import { listKeys } from '../../../ui/roving'
import { Section } from '../../../ui/Section'
import { Segmented } from '../../../ui/Segmented'
import { Select } from '../../../ui/Select'
import { StatusGlyph } from '../../../ui/StatusGlyph'
import { toast } from '../../../ui/toast'
import { act, useGet } from '../agents/api'
import { SettingRow } from '../frame/SettingRow'
import {
  inSource,
  keyed,
  LOG_MAX,
  LOG_STEP,
  type LogFilter,
  type LogSource,
  lineText,
  logQuery,
  logText,
} from './model'

const EVERY = 5000
const SOURCES = [
  { value: 'all', label: 'All' },
  { value: 'daemon', label: 'Daemon' },
  { value: 'web', label: 'Web pages' },
]
const FILTERS = [
  { value: 'all', label: 'All' },
  { value: 'warn', label: 'Warnings and errors' },
  { value: 'error', label: 'Errors' },
]

function Problems() {
  const problems = useGet<ProblemsPage>('/v1/problems')
  const dismiss = (p: Problem) =>
    void act('', () => send('POST', `/v1/problems/${encodeURIComponent(p.id)}/dismiss`, {}), problems)
  return (
    <Section title="Problems">
      <Loaded of={problems} empty={(d) => (d.problems.length ? undefined : 'No problem.')}>
        {(d) => (
          <ul class="rows" aria-label="Problems">
            {d.problems.map((p) => (
              <li key={p.id} class="row tall">
                <StatusGlyph state="fail" label="Problem" />
                <div class="two">
                  <b>{p.subject}</b>
                  <div class="s m">
                    {[p.message, p.host, new Date(p.since).toLocaleString()].filter(Boolean).join(' · ')}
                  </div>
                </div>
                <span class="act">
                  {p.route && (
                    <Link class="btn sm" to={p.route} aria-label={`Fix ${p.subject}`}>
                      Fix
                    </Link>
                  )}
                  <Button
                    small
                    disabled={!canWrite.value}
                    aria-label={`Dismiss ${p.subject}`}
                    onClick={() => dismiss(p)}
                  >
                    Dismiss
                  </Button>
                </span>
              </li>
            ))}
          </ul>
        )}
      </Loaded>
    </Section>
  )
}

// The query of the lines that show. The resource reads it at each load.
let shown = logQuery('all', 'all', '', LOG_STEP)

// The lines. The list is one Tab stop: Up and Down move between the lines, Enter opens one.
function Lines({ page }: { page: LogsPage }) {
  const [here, setHere] = useState<string>()
  const [open, setOpen] = useState<string>()
  const box = useRef<HTMLDivElement>(null)
  const atEnd = useRef(true)
  // The box follows the newest line until the reader scrolls up or opens a line.
  useLayoutEffect(() => {
    const el = box.current
    if (el && atEnd.current && !open) el.scrollTop = el.scrollHeight
  }, [page])
  const rows = keyed(page.lines)
  const stop = rows.some((r) => r.key === here) ? here : rows.at(-1)?.key
  return (
    // biome-ignore lint/a11y/useSemanticElements: a fieldset is for the fields of a form
    <div
      ref={box}
      class="log gen-log"
      role="group"
      aria-label="Log lines"
      onScroll={(e) => {
        const el = e.currentTarget
        atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 8
      }}
      onKeyDown={(e) => listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('button')])}
    >
      {rows.map(({ key, line }) => (
        <div key={key}>
          <button
            type="button"
            class="l"
            aria-expanded={key === open}
            tabIndex={key === stop ? 0 : -1}
            onFocus={() => setHere(key)}
            onClick={() => setOpen(key === open ? undefined : key)}
          >
            <span class="no">{new Date(line.at).toLocaleTimeString([], { hour12: false })}</span>
            <span>
              {line.level !== 'info' && (
                <b class={line.level === 'error' ? 'k-err' : 'k-ask'}>{line.level.toUpperCase()} </b>
              )}
              {lineText(line)}
            </span>
          </button>
          {key === open && (
            <dl class="gen-attrs">
              <dt>at</dt>
              <dd>{new Date(line.at).toLocaleString()}</dd>
              <dt>level</dt>
              <dd>{line.level}</dd>
              {Object.entries(line.attrs ?? {}).map(([k, v]) => (
                <div key={k} class="gen-attr">
                  <dt>{k}</dt>
                  <dd>{v}</dd>
                </div>
              ))}
            </dl>
          )}
        </div>
      ))}
    </div>
  )
}

export function Logs({ query }: RouteProps) {
  const level = (FILTERS.find((f) => f.value === query.get('level'))?.value ?? 'all') as LogFilter
  const source = (SOURCES.find((f) => f.value === query.get('source'))?.value ?? 'all') as LogSource
  const q = query.get('q') ?? ''
  const [limit, setLimit] = useState(LOG_STEP)
  shown = logQuery(level, source, q, limit)
  const logs = useResource(
    'settings-logs',
    (signal) => get<LogsPage>('/v1/logs', { query: shown, signal }),
    [],
  )
  useEffect(() => void logs.reload(), [logs, level, source, q, limit])
  useEffect(() => {
    const timer = setInterval(() => void logs.reload(), EVERY)
    return () => clearInterval(timer)
  }, [logs])

  const page = logs.data.value
  const lines = inSource(page?.lines ?? [], source)
  const copyAll = async () => {
    try {
      await copy(logText(lines))
      announce('Copied the lines')
      toast({ title: 'Copied the lines', state: 'pass' })
    } catch (err) {
      toast({ title: 'Not copied', body: String(err), state: 'fail' })
    }
  }
  const clear = async () => {
    const yes = await ask({
      title: 'Clear the log?',
      body: 'The daemon deletes its log lines.',
      yes: 'Clear',
      risk: true,
    })
    if (yes) await act('Cleared the log', () => send('DELETE', '/v1/logs'), logs)
  }

  return (
    <>
      <Problems />
      <Section title="Lines">
        <div class="f gen-bar">
          <input
            type="search"
            class="inp grow"
            aria-label="Search the log"
            placeholder="Search"
            value={q}
            onChange={(e) => setQuery({ q: e.currentTarget.value || undefined })}
          />
          <Segmented
            label="Source"
            options={SOURCES}
            value={source}
            onChange={(v) => setQuery({ source: v === 'all' ? undefined : v })}
          />
          <Segmented
            label="Level"
            options={FILTERS}
            value={level}
            onChange={(v) => setQuery({ level: v === 'all' ? undefined : v })}
          />
        </div>
        <Loaded of={logs} empty={() => (lines.length ? undefined : 'No line.')}>
          {(d) => <Lines page={{ ...d, lines }} />}
        </Loaded>
        <div class="f gen-acts">
          {page?.more && limit < LOG_MAX && (
            <Button small onClick={() => setLimit(limit + LOG_STEP)}>
              Show older lines
            </Button>
          )}
          <span class="grow" />
          <Button small icon="copy" disabled={!lines.length} onClick={() => void copyAll()}>
            Copy
          </Button>
          <Button small kind="risk" disabled={!canWrite.value} onClick={() => void clear()}>
            Clear
          </Button>
          <OpenIn target={{ logs: true }} />
        </div>
        {page && (
          <div class="fm">
            <SettingRow
              label="Detail"
              help={page.fixed ? 'An environment variable of the daemon sets the level.' : undefined}
            >
              {(c) => (
                <Select
                  {...c}
                  disabled={c.disabled || !!page.fixed}
                  value={page.level === 'debug' ? 'debug' : 'info'}
                  options={[
                    { value: 'info', label: 'Normal' },
                    { value: 'debug', label: 'Debug' },
                  ]}
                  onChange={(e) => {
                    const level = e.currentTarget.value
                    void act('Saved', () => send('PUT', '/v1/logs/settings', { level }), logs)
                  }}
                />
              )}
            </SettingRow>
          </div>
        )}
      </Section>
    </>
  )
}
