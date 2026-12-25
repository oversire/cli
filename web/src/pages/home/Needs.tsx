// The rows that wait, apart from the questions, with their buttons.
import { errorText, send } from '../../api/client'
import { canWrite } from '../../api/session'
import type { AppCallResult } from '../../api/wire/app-call'
import type { NeedsAct, NeedsList, NeedsRow } from '../../api/wire/work'
import { current, navigate, setQuery } from '../../shell/router'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { IconButton } from '../../ui/IconButton'
import { LinkButton } from '../../ui/LinkButton'
import { Menu, type MenuItem } from '../../ui/Menu'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import type { StatusKind } from '../../ui/StatusGlyph'
import { toast } from '../../ui/toast'
import { io } from '../work-kit/ItemMenu'
import { age } from '../work-kit/item'
import { write } from '../work-kit/state'
import { needsNow } from './data'
import { questionOf } from './model'

const FILTERS = [
  { value: 'all', label: 'All', kinds: [] },
  {
    value: 'blocked',
    label: 'Blocked',
    kinds: ['question', 'permission', 'gate', 'needsInput', 'blocked', 'stepEnded', 'roundLimit'],
  },
  { value: 'stuck', label: 'Stuck', kinds: ['stuck', 'usageLimit', 'runsStuck'] },
  { value: 'unfinished', label: 'Not finished', kinds: ['notFinished', 'openSubItems'] },
]

const STATES: Record<string, StatusKind> = {
  blocked: 'warn',
  stuck: 'warn',
  usageLimit: 'wait',
  runsStuck: 'warn',
  runFailed: 'fail',
  notFinished: 'warn',
  openSubItems: 'warn',
  done: 'pass',
  review: 'wait',
  mention: 'idle',
}

// The text of the daemon for a done item whose session holds a slot.
const FREES = 'Looks done · approve to free the slot'

async function post(path: string, body: object = {}): Promise<boolean> {
  if (!path.startsWith('/v1/')) return false
  try {
    const r = await send<Partial<AppCallResult> | undefined>('POST', path as `/v1/${string}`, body)
    if (r?.status && r.status !== 'ok') {
      toast({ title: r.summary ?? r.status, state: 'fail' })
      return false
    }
    if (r?.summary) toast({ title: r.summary })
    return true
  } catch (err) {
    toast({ title: errorText(err), state: 'fail' })
    return false
  }
}

async function run(act: NeedsAct & { path: string }): Promise<void> {
  if (act.ask && !(await ask({ title: act.label, body: act.ask, yes: act.label }))) return
  await post(act.path, act.body)
  await needsNow.reload()
}

async function approveAll(rows: NeedsRow[]): Promise<void> {
  for (const row of rows) {
    const act = row.acts.find((a) => a.path === '/v1/actions/status.approve')
    if (act?.path) await post(act.path, act.body)
  }
  await needsNow.reload()
}

async function statusForAll(): Promise<void> {
  const r = await write(io, 'status.refresh', { all: true })
  if (r) toast({ title: r.summary })
  await needsNow.reload()
}

const external = (page: string) => /^https?:\/\//.test(page)

// The page of a row in the app. A row with a page of a vendor opens its item.
const pageOf = (row: NeedsRow) => (external(row.page) ? (row.key ? `item/${row.key}` : '') : row.page)

// A button with no path opens the page of the row.
function Act({ row, act }: { row: NeedsRow; act: NeedsAct }) {
  if (act.path) {
    const path = act.path
    return canWrite.value ? (
      <Button small onClick={() => void run({ ...act, path })}>
        {act.label}
      </Button>
    ) : null
  }
  return external(row.page) ? (
    <a class="btn sm" href={row.page} target="_blank" rel="noopener">
      {act.label}
    </a>
  ) : (
    <LinkButton small to={row.page}>
      {act.label}
    </LinkButton>
  )
}

function More({ row }: { row: NeedsRow }) {
  if (!canWrite.value) return null
  const snooze = async () => {
    await post('/v1/needs/snooze', { id: row.id, hours: 24 })
    await needsNow.reload()
  }
  const items: MenuItem[] = [
    { label: 'Open', run: () => navigate(pageOf(row)) },
    { label: 'Snooze 1 day', icon: 'clock', run: () => void snooze() },
  ]
  return <Menu trigger={<IconButton small icon="more" label={`Actions of ${row.key}`} />} items={items} />
}

export function Needs({ needs, asked }: { needs: NeedsList; asked: ReadonlySet<string> }) {
  const show = current.value.query.get('show') ?? 'all'
  const rest = needs.rows.filter((r) => !asked.has(questionOf(r) ?? ''))
  const filter = FILTERS.find((f) => f.value === show)
  const rows = filter?.kinds.length ? rest.filter((r) => filter.kinds.includes(r.kind)) : rest
  const frees = rest.filter((r) => r.kind === 'done' && r.reason === FREES)
  const now = new Date()
  return (
    <Section title="Needs you" count={rows.length}>
      <div class="home-bar">
        <Chips
          label="Show"
          value={[show]}
          onChange={(next) => {
            const picked = next.find((v) => v !== show)
            setQuery({ show: picked === 'all' ? undefined : picked })
          }}
          options={FILTERS}
        />
        <span class="grow" />
        {canWrite.value && (
          <>
            {frees.length > 1 && (
              <Button small onClick={() => void approveAll(frees)}>
                Approve all {frees.length}
              </Button>
            )}
            <Button small kind="ghost" onClick={() => void statusForAll()}>
              Status for all
            </Button>
          </>
        )}
      </div>
      {rows.length === 0 ? (
        <p class="empty">Nothing else waits for you.</p>
      ) : (
        <div class="home-list">
          <Rows label="Needs you">
            {rows.map((r) => (
              <Row
                key={`${r.kind}|${r.key}`}
                id={r.id}
                to={pageOf(r)}
                title={r.title || r.reason}
                state={STATES[r.kind] ?? 'you'}
                k={r.key}
                sub={[r.title && r.reason, r.detail, age(r.at, now)].filter(Boolean).join(' · ')}
                actions={
                  <>
                    {r.acts.map((a) => (
                      <Act key={a.label} row={r} act={a} />
                    ))}
                    <More row={r} />
                  </>
                }
                showActions
              />
            ))}
          </Rows>
        </div>
      )}
    </Section>
  )
}
