// The live page: each slot of each machine, the chosen run with its log, and what waits.
import { useRef, useState } from 'preact/hooks'
import type { VerifyRun } from '../../api/wire/verify-run'
import type { RouteProps } from '../../shell/registry'
import { navigate, setQuery } from '../../shell/router'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { LogView } from '../../ui/LogView'
import { PageHead } from '../../ui/PageHead'
import { Pane } from '../../ui/Pane'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { Strip } from '../../ui/Strip'
import { conductRuns, machines, useData, useNow, useRunLog, useRuns, week } from './data'
import { RunDialogs } from './dialogs'
import { liveStrip } from './lanes'
import { Problems, RunRow, RunsActions, RunsTabs } from './list'
import { liveAnswer, liveTitle, pickRun, type RunItem, repoName, verifyMark, verifyPath } from './model'
import { useStateNews } from './news'
import { Cells } from './verify'
import { clock, progress, tally, units, verifyTitle } from './verifyText'

function Peek({ run, now }: { run: VerifyRun; now: number }) {
  const log = useRunLog(run.id, 16_384)
  const [unit, setUnit] = useState<string>()
  const list = units(run, log.spans)
  const t = tally(list)
  const count = [progress(run, list), t.cached ? `${t.cached} from the cache` : ''].filter(Boolean).join(', ')
  const mark = verifyMark(run)
  useStateNews(mark.word, run.command ?? 'The run')
  return (
    <Section title="Selected run">
      <div class="f run-peek">
        <Status state={mark.state}>{mark.word}</Status>
        <b class="run-cmd">{run.command || run.tool}</b>
        <span class="m">{repoName(run.repo)}</span>
        {run.item && (
          <Link class="k" to={`item/${run.item}`}>
            {run.item}
          </Link>
        )}
        <span class="grow" />
        <LinkButton small to={verifyPath(run.id)}>
          Open
        </LinkButton>
      </div>
      {run.stall && (
        <p class="run-stall">
          {verifyTitle(run, list, now)}. {run.stall.hint}
        </p>
      )}
      <div class="f run-peek">
        <span class="s m">{count}</span>
        <span class="grow" />
        <span class="s m">{clock(run, now)}</span>
      </div>
      <Cells list={list} />
      <LogView
        label="Log of the selected run"
        lines={log.lines}
        live={run.state === 'running'}
        unit={unit}
        onClearUnit={() => setUnit(undefined)}
      />
    </Section>
  )
}

function Waits({ items }: { items: RunItem[] }) {
  const waiting = items.filter(
    (i) => i.active && (i.verify?.state === 'queued' || (i.ci && i.mark.state !== 'run')),
  )
  return (
    <Section title="Waits" count={waiting.length}>
      {waiting.length === 0 && <p class="s m">No run waits.</p>}
      {waiting.length > 0 && (
        <Rows label="Runs that wait">
          {waiting.map((i) => (
            <Row
              key={i.id}
              id={`wait:${i.id}`}
              to={i.to}
              title={i.title}
              state={i.mark.state}
              sub={i.verify ? i.verify.reason || `No free slot on ${i.verify.machine}` : i.mark.word}
            />
          ))}
        </Rows>
      )}
    </Section>
  )
}

function Finished({ items }: { items: RunItem[] }) {
  const ended = items.filter((i) => !i.active).slice(0, 6)
  return (
    <Section title="Finished">
      {ended.length === 0 && <p class="s m">No run ended.</p>}
      {ended.length > 0 && (
        <Rows label="Finished runs">
          {ended.map((i) =>
            i.verify?.selection?.mode === 'cached' ? (
              <Row key={i.id} id={i.id} to={i.to} title={i.title} state={i.mark.state} sub="Cached" />
            ) : (
              <RunRow key={i.id} run={i} />
            ),
          )}
        </Rows>
      )}
    </Section>
  )
}

function Conductors() {
  const runs = useData(conductRuns()).data.value ?? []
  if (!runs.length) return null
  return (
    <Section title="Conductor runs" count={runs.length}>
      <Rows label="Open conductor runs">
        {runs.map((r) => (
          <Row
            key={r.id}
            id={`conduct:${r.id}`}
            to={`run/conduct/${encodeURIComponent(r.id)}`}
            title={r.scope.title}
            state={r.state === 'paused' || r.state === 'waiting' ? 'wait' : 'run'}
            sub={`${r.state} · ${r.tickets.length} tickets · ${r.machine}`}
          />
        ))}
      </Rows>
    </Section>
  )
}

export function LivePage({ query }: Pick<RouteProps, 'query'>) {
  const { ci, verify, items } = useRuns()
  const slots = useData(machines())
  const stats = useData(week())
  const now = useNow(items.some((i) => i.active))
  const runs = verify.data.value?.runs ?? []
  // A live update does not move the selection.
  const kept = useRef<string | undefined>(undefined)
  const find = (id: string | null | undefined) => runs.find((r) => r.id === id)
  const selected = find(query.get('run')) ?? find(kept.current) ?? pickRun(runs)
  kept.current = selected?.id
  const strip = liveStrip(slots.data.value?.machines ?? [], runs, ci.data.value?.runs ?? [], now)
  const open = (id: string) => {
    const item = items.find((i) => i.id === id)
    if (item) navigate(item.to)
  }
  const select = (id: string) => {
    const item = items.find((i) => i.id === id)
    if (item?.verify) setQuery({ run: item.verify.id })
    else open(id)
  }
  const loaded = verify.data.value !== undefined || ci.data.value !== undefined
  return (
    <div class="pg fix">
      <PageHead
        title={loaded ? liveTitle(items) : 'Runs'}
        answer={liveAnswer(items, stats.data.value, now)}
        actions={<RunsActions />}
      />
      <RunsTabs />
      <Pane>
        <Problems ci={ci} verify={verify} />
        {!loaded && <p class="empty">Loading</p>}
        {strip.lanes.length > 0 && (
          <Strip
            label="Slots of the machines"
            lanes={strip.lanes}
            blocks={strip.blocks}
            range="live"
            selected={selected && `v:${selected.id}`}
            onSelect={select}
            onOpen={open}
          />
        )}
        <div class="run-cols">
          <div class="run-main">
            {selected ? (
              <Peek key={selected.id} run={selected} now={now} />
            ) : (
              loaded && <p class="empty">No Verify run.</p>
            )}
          </div>
          <div class="run-side">
            <Waits items={items} />
            <Finished items={items} />
            <Conductors />
          </div>
        </div>
      </Pane>
      <RunDialogs />
    </div>
  )
}
