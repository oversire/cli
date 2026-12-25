// The page of one Verify run.
import { useState } from 'preact/hooks'
import { get } from '../../api/client'
import { resource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { VerifyRun, VerifySpan } from '../../api/wire/verify-run'
import type { RouteProps } from '../../shell/registry'
import { Bar } from '../../ui/Bar'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { Facts } from '../../ui/Facts'
import { IconButton } from '../../ui/IconButton'
import { Loaded } from '../../ui/Loaded'
import { LogView } from '../../ui/LogView'
import { Menu } from '../../ui/Menu'
import { PageHead } from '../../ui/PageHead'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { StatusGlyph, type StatusKind } from '../../ui/StatusGlyph'
import { Strip } from '../../ui/Strip'
import { duration } from '../../ui/stripLayout'
import { copyLink, copyText, startAgain, stopRun } from './actions'
import { type RunLog, useData, useNow, useRunLog } from './data'
import { fixVerify, RunDialogs, showWorkflow } from './dialogs'
import { partStrip } from './lanes'
import { lineOfTest } from './lines'
import { verifyItem, verifyMark, verifyPath } from './model'
import { useStateNews } from './news'
import {
  copyCommand,
  elapsed,
  slowest,
  tally,
  type Unit,
  units,
  verifyAnswer,
  verifyTitle,
} from './verifyText'

const UNIT: Record<Unit['state'], [StatusKind, string]> = {
  running: ['run', 'runs now'],
  passed: ['pass', 'passed'],
  cached: ['idle', 'from the cache'],
  failed: ['fail', 'failed'],
  skipped: ['stop', 'did not run'],
  waits: ['queue', 'waits'],
}

// The count of the parts in each state, in words.
export function Counts({ list }: { list: Unit[] }) {
  const t = tally(list)
  const rest: [StatusKind, number, string][] = [
    ['pass', t.passed, 'passed'],
    ['idle', t.cached, 'from the cache'],
    ['fail', t.failed, 'failed'],
    ['run', t.running, t.running === 1 ? 'runs now' : 'run now'],
    ['queue', list.filter((u) => u.state === 'waits').length, 'wait'],
  ]
  if (list.length === 0) return null
  return (
    <ul class="f run-counts" aria-label="Parts">
      {rest.map(([state, n, word]) =>
        n ? (
          <li key={word} class="f">
            <StatusGlyph state={state} />
            {n} {word}
          </li>
        ) : null,
      )}
    </ul>
  )
}

// One cell for each part. The words of Counts give the same data.
export function Cells({ list }: { list: Unit[] }) {
  return (
    <div class="run-cells" aria-hidden="true">
      {list.map((u) => (
        <i key={u.name} class={u.state} title={`${u.name}: ${UNIT[u.state][1]}`} />
      ))}
    </div>
  )
}

type PartsProps = {
  run: VerifyRun
  spans: VerifySpan[]
  now: number
  unit: string | undefined
  pick(unit: string): void
}

function Parts({ run, spans, now, unit, pick }: PartsProps) {
  const list = units(run, spans)
  const parts = partStrip(run, spans, now)
  if (parts.kind === 'strip')
    return (
      <>
        <Strip
          label="Parts of the run"
          lanes={parts.lanes}
          blocks={parts.blocks}
          marks={parts.marks}
          range={parts.range}
          selected={unit}
          onSelect={pick}
        />
        {parts.note && <p class="s m">{parts.note}</p>}
      </>
    )
  if (parts.kind === 'cells')
    return (
      <ul class="run-units" aria-label="Parts of the run">
        {list.map((u) => (
          <li key={u.name}>
            <button type="button" class="chip" aria-pressed={u.name === unit} onClick={() => pick(u.name)}>
              <StatusGlyph state={UNIT[u.state][0]} label={UNIT[u.state][1]} />
              {u.name}
            </button>
          </li>
        ))}
      </ul>
    )
  if (!run.usualMs || run.state !== 'running') return null
  const spent = elapsed(run, now)
  return (
    <Bar
      label={`${duration(spent)} of about ${duration(run.usualMs)}`}
      parts={[{ percent: Math.min(100, (spent / run.usualMs) * 100), state: 'run' }]}
    />
  )
}

function Actions({ run, log }: { run: VerifyRun; log: RunLog }) {
  const item = verifyItem(run)
  const again = !item.active && Boolean(run.command)
  const text = () => log.lines.map((l) => l.text).join('\n')
  return (
    <>
      {canWrite.value && item.failed && (
        <Button kind="main" onClick={() => fixVerify(run)}>
          Ask an agent to fix it
        </Button>
      )}
      {canWrite.value && item.active && (
        <Button kind="risk" icon="stop" onClick={() => void stopRun(run)}>
          Stop
        </Button>
      )}
      {canWrite.value && again && (
        <Button icon="runs" onClick={() => void startAgain(run.id, { fresh: true, full: run.full })}>
          Run again
        </Button>
      )}
      <Menu
        trigger={<IconButton icon="more" label="More actions" />}
        items={[
          {
            label: 'Copy the command',
            icon: 'term',
            disabled: !run.command,
            run: () => void copyText(copyCommand(run), 'The command is copied'),
          },
          { label: 'Copy link', icon: 'link', run: () => void copyLink(verifyPath(run.id)) },
          { label: 'Copy the log', icon: 'copy', run: () => void copyText(text(), 'The log is copied') },
          ...(canWrite.value
            ? [{ label: 'Run a workflow…', icon: 'runs' as const, run: () => showWorkflow() }]
            : []),
        ]}
      />
    </>
  )
}

const at = (text: string | undefined) => (text ? new Date(text).toLocaleString() : undefined)

function facts(run: VerifyRun) {
  const commit = run.head && `${run.head.slice(0, 8)}${run.clean ? ', clean' : ', with changes'}`
  const saved = run.answers && `${run.answers.cached} from the cache, ${run.answers.shared} shared`
  const rows: [string, string | undefined][] = [
    ['Command', run.command],
    ['Repository', run.path ? `${run.repo}/${run.path}` : run.repo],
    ['Commit', commit],
    ['Machine', run.machine],
    ['Requester', run.requester],
    ['Session', run.session],
    ['Toolchains', run.toolchains?.map((t) => `${t.name} ${t.version}`).join(', ')],
    ['Waiters', run.waiters ? `${run.waiters}` : undefined],
    ['Saved answers', saved],
    ['Queued', at(run.queuedAt)],
    ['Started', at(run.startedAt)],
    ['Ended', at(run.endedAt)],
    ['Exit', run.exit === undefined ? undefined : `${run.exit}`],
    ['Reason', run.reason],
    ['No output since', at(run.stall?.since)],
  ]
  return rows.flatMap(([term, value]) => (value ? [{ term, value }] : []))
}

type SideProps = {
  run: VerifyRun
  list: Unit[]
  pick(unit: string): void
  find(test: string): void
}

function Side({ run, list, pick, find }: SideProps) {
  const failed = run.failedTests ?? []
  const slow = slowest(list)
  return (
    <aside class="run-side">
      {failed.length > 0 && (
        <Box>
          <Section title="Failed tests" count={failed.length}>
            <ul class="run-list">
              {failed.map((t) => (
                <li key={t}>
                  <span class="run-name">{t}</span>
                  <Button small onClick={() => find(t)}>
                    Go to the line
                  </Button>
                </li>
              ))}
            </ul>
          </Section>
        </Box>
      )}
      {slow.length > 0 && (
        <Section title="Slowest">
          <ul class="run-list">
            {slow.map((u) => (
              <li key={u.name}>
                <button type="button" class="run-pick" onClick={() => pick(u.name)}>
                  {u.name}
                </button>
                <span class="s m">{duration(u.ms ?? 0)}</span>
              </li>
            ))}
          </ul>
        </Section>
      )}
      <Section title="Details">
        <Facts items={facts(run)} />
      </Section>
    </aside>
  )
}

function Body({ run, log, now }: { run: VerifyRun; log: RunLog; now: number }) {
  const [unit, setUnit] = useState<string>()
  const [goto, setGoto] = useState<{ id: string }>()
  const [lost, setLost] = useState<string>()
  const spans = log.spans.length ? log.spans : (run.spans ?? [])
  const list = units(run, spans)
  const active = verifyItem(run).active
  const pick = (name: string) => setUnit((u) => (u === name ? undefined : name))
  const find = (test: string) => {
    const id = lineOfTest(log.lines, test)
    setLost(id ? undefined : test)
    if (!id) return
    setUnit(undefined)
    setGoto({ id })
  }
  return (
    <>
      {run.stall && run.state === 'running' && (
        <div class="note">
          <Status state="you">Stalled</Status>
          <span class="grow">
            {run.stall.hint}
            {run.stall.screenLocked ? ' The screen is locked.' : ''}
          </span>
        </div>
      )}
      <Counts list={list} />
      <Parts run={run} spans={spans} now={now} unit={unit} pick={pick} />
      <div class="run-cols">
        <div class="run-main">
          {log.error && (
            <div class="note" role="alert">
              <Status state="warn">Log</Status>
              <span class="grow">{log.error}</span>
            </div>
          )}
          {lost && <p class="s m">The log has no line with {lost}.</p>}
          {log.done && log.lines.length === 0 ? (
            <p class="empty">No output kept for this run.</p>
          ) : (
            <LogView
              label="Log of the run"
              lines={log.lines}
              live={active}
              unit={unit}
              onClearUnit={() => setUnit(undefined)}
              goto={goto}
            />
          )}
        </div>
        <Side run={run} list={list} pick={pick} find={find} />
      </div>
    </>
  )
}

export function VerifyPage({ params }: RouteProps) {
  const id = params.id ?? ''
  const r = useData(
    resource(
      `runs:verify:${id}`,
      (signal) => get<VerifyRun>(`/v1/verify/runs/${encodeURIComponent(id)}`, { signal }),
      { verify: (frame) => (frame.run as VerifyRun | undefined)?.id === id },
    ),
  )
  const run = r.data.value
  const log = useRunLog(id)
  const now = useNow(run !== undefined && verifyItem(run).active)
  useStateNews(run && verifyMark(run).word, run?.command ?? 'The run')
  return (
    <div class="pg">
      <PageHead
        title={
          run
            ? verifyTitle(run, units(run, log.spans.length ? log.spans : (run.spans ?? [])), now)
            : 'Verify run'
        }
        answer={run ? verifyAnswer(run, now) : undefined}
        actions={run ? <Actions run={run} log={log} /> : undefined}
        crumb={[
          { to: 'runs', label: 'Runs' },
          { to: 'runs/all?chips=verify', label: 'Verify' },
          ...(run?.item ? [{ to: `item/${run.item}`, label: run.item }] : []),
        ]}
      />
      {run ? <Body key={run.id} run={run} log={log} now={now} /> : <Loaded of={r}>{() => <p />}</Loaded>}
      <RunDialogs />
    </div>
  )
}
