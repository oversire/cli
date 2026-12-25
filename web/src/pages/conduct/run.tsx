// The page of one conductor run. A live update moves no focus; only a click starts a write.
import { useEffect, useRef } from 'preact/hooks'
import { errorText, get, send } from '../../api/client'
import { type Resource, reloadLive, useResource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { ConductRun } from '../../api/wire/conduct'
import { registry } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { announce } from '../../ui/announce'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { Strip } from '../../ui/Strip'
import { toast } from '../../ui/toast'
import {
  blockKey,
  clock,
  gateLines,
  isOpen,
  needs,
  runAnswer,
  runTitle,
  scopeName,
  ticketLine,
  ticketState,
  tokenLine,
  upNext,
  workerStrip,
} from './model'

const READ_MS = 10_000

function useRun(id: string): Resource<ConductRun> {
  const run = useResource(
    `conduct:${id}`,
    (signal) => get<ConductRun>(`/v1/runs/${encodeURIComponent(id)}`, { signal }),
    { conductRun: (frame) => (frame.run as ConductRun | undefined)?.id === id },
  )
  // The tokens and the forecast change with no frame.
  const data = run.data.value
  const open = data ? isOpen(data) : false
  useEffect(() => {
    if (!open) return
    const timer = setInterval(() => void run.reload(), READ_MS)
    return () => clearInterval(timer)
  }, [open, run])
  return run
}

async function change(id: string, verb: 'pause' | 'resume' | 'stop', failed: string): Promise<void> {
  try {
    const run = await send<ConductRun>('POST', `/v1/runs/${encodeURIComponent(id)}/${verb}`, {})
    toast({ title: `The run is ${run.state}`, state: 'pass' })
  } catch (err) {
    toast({ title: failed, body: errorText(err), state: 'fail' })
  }
  await reloadLive()
}

async function stop(id: string): Promise<void> {
  const body = 'Workers stop at their next safe point. The run branch and the groups stay.'
  if (await ask({ title: 'Stop this run?', body, yes: 'Stop the run', risk: true }))
    await change(id, 'stop', 'The run did not stop')
}

function Actions({ run }: { run: ConductRun }) {
  const session = run.conductor.session
  const review = run.state === 'done' && run.scope.key
  return (
    <>
      {canWrite.value && run.state === 'running' && (
        <Button data-fid="pause" onClick={() => void change(run.id, 'pause', 'The run did not pause')}>
          Pause
        </Button>
      )}
      {canWrite.value && run.state === 'paused' && (
        <Button data-fid="pause" onClick={() => void change(run.id, 'resume', 'The run did not resume')}>
          Resume
        </Button>
      )}
      {canWrite.value && isOpen(run) && (
        <Button kind="risk" data-fid="stop" onClick={() => void stop(run.id)}>
          Stop
        </Button>
      )}
      {session && registry().has('session') && (
        <LinkButton kind="ghost" to={`session/${encodeURIComponent(session)}`}>
          Conductor session
        </LinkButton>
      )}
      {review && registry().has('item/changes') && (
        <LinkButton kind="main" to={`item/${review}/changes`}>
          Review
        </LinkButton>
      )}
    </>
  )
}

// The changes that the user waits for go to the live region.
function useNews(run: ConductRun) {
  const text = `${run.scope.title}: ${run.state}. ${runTitle(run)}.`
  const before = useRef(text)
  useEffect(() => {
    if (before.current !== text) announce(text)
    before.current = text
  }, [text])
}

function Body({ run }: { run: ConductRun }) {
  useNews(run)
  const now = Date.now()
  const { lanes, blocks } = workerStrip(run)
  const next = upNext(run)
  const waiting = needs(run)
  const tokens = tokenLine(run)
  const to = run.ended ? new Date(run.ended).getTime() : now
  const from = new Date(run.started).getTime()
  return (
    <>
      {waiting.length > 0 && (
        <Section title="Needs you" count={waiting.length}>
          <ul class="cd-list">
            {waiting.map((n) => (
              <li key={n.key ?? n.text} class="note">
                <Status state="you">{n.key ?? 'Run'}</Status>
                <span class="grow">{n.text}</span>
              </li>
            ))}
          </ul>
        </Section>
      )}
      <Strip
        label="Workers of the run"
        lanes={lanes}
        blocks={blocks}
        range={{ from, to: Math.max(to, from + 60_000) }}
        onOpen={(id) => navigate(`item/${blockKey(id)}`)}
      />
      <div class="cd-cols">
        <div class="cd-col">
          <Section title="Tickets" count={run.tickets.length}>
            <Rows label="Tickets of the run">
              {run.tickets.map((t) => (
                <Row
                  key={t.key}
                  id={`ticket:${t.key}`}
                  to={`item/${t.key}`}
                  title={t.title}
                  k={t.key}
                  state={ticketState(run, t).state}
                  sub={ticketLine(run, t, now)}
                />
              ))}
            </Rows>
          </Section>
          {isOpen(run) && (
            <Section title="Next tickets" count={next.ready.length}>
              {next.ready.length > 0 && (
                <ul class="cd-list">
                  {next.ready.map((t) => (
                    <li key={t.key}>
                      <Link to={`item/${t.key}`}>{t.key}</Link> {t.title}
                      <span class="s m"> · {t.why}</span>
                    </li>
                  ))}
                </ul>
              )}
              <p class="s m">
                {next.ready.length} ready · {next.waits} wait on a blocker. They join when their last blocker
                merges.
              </p>
            </Section>
          )}
        </div>
        <div class="cd-col">
          <Section title="Gates">
            <ul class="cd-list">
              {gateLines(run).map((line) => (
                <li key={line}>{line}</li>
              ))}
            </ul>
          </Section>
          {tokens && (
            <Section title="Tokens">
              <p>{tokens}</p>
            </Section>
          )}
          <Section title="What happened">
            {run.log.length === 0 && <p class="s m">No line yet.</p>}
            <ol class="cd-list cd-log" aria-label="Log of the run, newest first">
              {[...run.log].reverse().map((l) => (
                <li key={`${l.at} ${l.text}`}>
                  <time class="k" dateTime={l.at}>
                    {clock(l.at)}
                  </time>
                  <span>{l.text}</span>
                </li>
              ))}
            </ol>
          </Section>
        </div>
      </div>
    </>
  )
}

export function RunPage({ id }: { id: string }) {
  const run = useRun(id)
  const data = run.data.value
  const crumb = [{ to: 'runs', label: 'Runs' }, ...(data ? [scopeName(data.scope)] : [])]
  return (
    <div class="pg">
      <PageHead
        title={data ? runTitle(data) : 'Conductor run'}
        crumb={crumb}
        answer={data && `${data.scope.title}. ${runAnswer(data)}`}
        actions={data && <Actions run={data} />}
      />
      <Loaded of={run}>{(r) => <Body run={r} />}</Loaded>
    </div>
  )
}
