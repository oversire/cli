// The page of one CI run: the jobs, their steps and the log of one job.
import { useEffect, useMemo, useState } from 'preact/hooks'
import { ApiError, errorText, get, send } from '../../api/client'
import { resource } from '../../api/resource'
import { canWrite } from '../../api/session'
import type { CIExplanation, CIJob, CILogView, CIRunAnswer, CIRunView } from '../../api/wire/ci'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { IconButton } from '../../ui/IconButton'
import { Loaded } from '../../ui/Loaded'
import { LogView } from '../../ui/LogView'
import { Menu, type MenuItem } from '../../ui/Menu'
import { PageHead } from '../../ui/PageHead'
import { Section } from '../../ui/Section'
import { Status } from '../../ui/Status'
import { STATE_WORDS, StatusGlyph } from '../../ui/StatusGlyph'
import { Strip } from '../../ui/Strip'
import { duration } from '../../ui/stripLayout'
import { toast } from '../../ui/toast'
import { cancelCI, copyLink, copyText, ignore, rerun, rerunJob } from './actions'
import { ciAnswer, ciTitle, jobStrip, pickJob } from './ciText'
import { sessions, useData, useNow } from './data'
import { fixCI, RunDialogs, showApprove, showWorkflow } from './dialogs'
import { hasSession } from './fix'
import { LogBook } from './lines'
import { ciPath, githubMark, time } from './model'
import { useStateNews } from './news'

const FRESH = 20_000 // the daemon reads GitHub for one run at most this often

const runRoute = (id: string) => `/v1/ci/runs/${encodeURIComponent(id)}` as const

const openGitHub = (url: string) => void window.open(url, '_blank', 'noopener')

function jobLines(run: CIRunView, job: string, signal?: AbortSignal) {
  return get<CILogView>(`/v1/ci/jobs/${encodeURIComponent(job)}/log`, {
    query: { repo: run.repo, lines: 2000 },
    ...(signal ? { signal } : {}),
  })
}

async function copyJobLog(run: CIRunView, job: CIJob): Promise<void> {
  try {
    const log = await jobLines(run, job.id)
    await copyText(log.lines.join('\n'), 'The log is copied')
  } catch (err) {
    toast({ title: 'The log is not copied', body: errorText(err), state: 'fail' })
  }
}

function explanation(run: CIRunView) {
  return resource(
    `runs:cause:${run.repo}:${run.id}:${run.attempt}`,
    async (signal) => {
      try {
        return await get<CIExplanation>(`${runRoute(run.id)}/explain`, {
          query: { repo: run.repo, attempt: run.attempt },
          signal,
        })
      } catch (err) {
        // No saved answer.
        if (err instanceof ApiError && err.status === 404) return null
        throw err
      }
    },
    { store: true },
  )
}

// The saved cause of a failed run. A click starts an AI job.
function Cause({ run, job }: { run: CIRunView; job: string | undefined }) {
  const r = useData(explanation(run))
  const [asks, setAsks] = useState(false)
  const explain = async () => {
    setAsks(true)
    try {
      const body = { repo: run.repo, attempt: run.attempt, ...(job ? { job } : {}) }
      await send<CIExplanation>('POST', `${runRoute(run.id)}/explain`, body)
      await r.reload()
    } catch (err) {
      toast({ title: 'No explanation', body: errorText(err), state: 'fail' })
    }
    setAsks(false)
  }
  const cause = r.data.value
  if (!cause && !canWrite.value) return null
  return (
    <Box>
      <Section title="Cause">
        {cause ? (
          <>
            <p>{cause.cause}</p>
            <p>{cause.fix}</p>
            <p class="s m">
              {cause.confidence} confidence, {new Date(cause.at).toLocaleString()}
            </p>
          </>
        ) : (
          <Button small disabled={asks} onClick={() => void explain()}>
            {asks ? 'The AI reads the log' : 'Explain'}
          </Button>
        )}
      </Section>
    </Box>
  )
}

function jobMenu(run: CIRunView, job: CIJob, attempt: string | undefined): MenuItem[] {
  const to = `${ciPath(run.repo ?? '', run.id)}?job=${job.id}${attempt ? `&attempt=${attempt}` : ''}`
  const { url } = job
  const items: (MenuItem | false | undefined)[] = [
    url !== undefined && { label: 'Open on GitHub', icon: 'link', run: () => openGitHub(url) },
    { label: 'Copy the log', icon: 'copy', run: () => void copyJobLog(run, job) },
    { label: 'Copy link', icon: 'link', run: () => void copyLink(to) },
    canWrite.value &&
      run.status === 'completed' && {
        label: 'Re-run this job',
        icon: 'runs',
        run: () => void rerunJob(run, job.id),
      },
  ]
  return items.filter((i): i is MenuItem => Boolean(i))
}

function Jobs({ run, jobs, job }: { run: CIRunView; jobs: CIJob[]; job: CIJob }) {
  return (
    <div class="f run-jobs">
      <fieldset class="chips">
        <legend class="sr">Job</legend>
        {jobs.map((j) => {
          const mark = githubMark(j.status, j.conclusion)
          return (
            <button
              key={j.id}
              type="button"
              class="chip"
              aria-pressed={j.id === job.id}
              onClick={() => setQuery({ job: j.id })}
            >
              <StatusGlyph state={mark.state} label={mark.word} />
              {j.name}
            </button>
          )
        })}
      </fieldset>
      <Menu
        trigger={<IconButton small icon="more" label={`Actions for the job ${job.name}`} />}
        items={jobMenu(run, job, undefined)}
      />
    </div>
  )
}

function JobLog({ run, job }: { run: CIRunView; job: CIJob }) {
  const r = useData(
    resource(`runs:job-log:${run.repo}:${job.id}`, (signal) => jobLines(run, job.id, signal), {}),
  )
  const log = r.data.value
  const lines = useMemo(() => (log ? new LogBook().add(log.lines.join('\n'), true) : []), [log])
  return (
    <Loaded of={r} empty={(l) => (l.lines.length ? undefined : 'GitHub has no log for this job.')}>
      {(l) => (
        <>
          {l.truncated && <p class="s m">This is the end of the log. GitHub has the rest.</p>}
          <LogView label={`Log of the job ${job.name}`} lines={lines} />
        </>
      )}
    </Loaded>
  )
}

function Steps({ job, now }: { job: CIJob; now: number }) {
  return (
    <>
      <p class="s m">GitHub gives the log when the job ends. The steps update each 20 seconds.</p>
      <ul class="run-list" aria-label={`Steps of the job ${job.name}`}>
        {(job.steps ?? []).map((s, i) => {
          const { state } = githubMark(s.status, s.conclusion)
          const start = time(s.startedAt)
          return (
            <li key={i}>
              <Status state={state}>{STATE_WORDS[state]}</Status>
              <span class="run-name">{s.name}</span>
              <span class="s m">
                {start === undefined ? '' : duration((time(s.completedAt) ?? now) - start)}
              </span>
            </li>
          )
        })}
      </ul>
    </>
  )
}

function Actions({ run, attempt }: { run: CIRunView; attempt: string | undefined }) {
  const ended = run.status === 'completed'
  const failed = run.conclusion === 'failure'
  const items: MenuItem[] = [
    { label: 'Open on GitHub', icon: 'link', run: () => openGitHub(run.url) },
    { label: 'Copy link', icon: 'link', run: () => void copyLink(ciPath(run.repo ?? '', run.id)) },
    ...Array.from({ length: run.attempt - 1 }, (_, i) => ({
      label: `Show attempt ${i + 1}`,
      icon: 'clock' as const,
      run: () => setQuery({ attempt: `${i + 1}`, job: undefined }),
    })),
    ...(attempt
      ? [
          {
            label: 'Show the newest attempt',
            icon: 'clock' as const,
            run: () => setQuery({ attempt: undefined, job: undefined }),
          },
        ]
      : []),
    ...(canWrite.value && failed
      ? [
          {
            label: run.ignored ? 'Count this failure again' : 'Ignore this failure',
            icon: 'eye' as const,
            run: () => void ignore(run),
          },
        ]
      : []),
    ...(canWrite.value
      ? [{ label: 'Run a workflow…', icon: 'runs' as const, run: () => showWorkflow(run.repo) }]
      : []),
  ]
  return (
    <>
      {canWrite.value && failed && (
        <Button kind="main" onClick={() => void fixCI(run)}>
          Ask an agent to fix it
        </Button>
      )}
      {canWrite.value && run.status === 'waiting' && (
        <Button kind="main" onClick={() => showApprove(run)}>
          Approve
        </Button>
      )}
      {canWrite.value && !ended && (
        <Button kind="risk" icon="stop" onClick={() => void cancelCI(run)}>
          Cancel
        </Button>
      )}
      {canWrite.value && ended && failed && (
        <Button icon="runs" onClick={() => void rerun(run, true)}>
          Re-run failed jobs
        </Button>
      )}
      {canWrite.value && ended && <Button onClick={() => void rerun(run, false)}>Re-run all</Button>}
      <Menu trigger={<IconButton icon="more" label="More actions" />} items={items} />
    </>
  )
}

function Notes({ run }: { run: CIRunView }) {
  const list = useData(sessions()).data.value ?? []
  const notes = [
    run.flaky && 'This workflow is flaky: it failed and then passed on the same commit.',
    run.ignored && 'You ignore this failure.',
    run.attempt > 1 && `Attempt ${run.attempt}.`,
    hasSession(list, run.item) && `A session works on ${run.item}.`,
  ].filter(Boolean)
  return notes.length ? <p class="s m">{notes.join(' ')}</p> : null
}

function Body({ run, chosen, now }: { run: CIRunView; chosen: string | undefined; now: number }) {
  const jobs = run.jobs ?? []
  const job = pickJob(jobs, chosen)
  if (!job) return <p class="empty">This run has no job yet.</p>
  const strip = jobStrip(jobs, now)
  return (
    <>
      <Notes run={run} />
      {strip && (
        <Strip
          label="Steps of the jobs"
          lanes={strip.lanes}
          blocks={strip.blocks}
          range={strip.range}
          onSelect={(id) => setQuery({ job: id.slice(0, id.lastIndexOf(':')) })}
        />
      )}
      <Jobs run={run} jobs={jobs} job={job} />
      {run.conclusion === 'failure' && <Cause key={run.attempt} run={run} job={undefined} />}
      {job.status === 'completed' ? (
        <JobLog key={job.id} run={run} job={job} />
      ) : (
        <Steps job={job} now={now} />
      )}
    </>
  )
}

// While the run is open and the tab shows, the daemon reads GitHub again.
function useFresh(repo: string, id: string, open: boolean, reload: () => Promise<void>): void {
  useEffect(() => {
    if (!open) return
    const timer = setInterval(async () => {
      if (document.hidden) return
      // Too soon gives 429. The data of before stays.
      await get(runRoute(id), { query: { repo, fresh: 1 } }).catch(() => undefined)
      await reload()
    }, FRESH)
    return () => clearInterval(timer)
  }, [repo, id, open, reload])
}

export function CIPage({ params, query }: RouteProps) {
  const repo = `${params.org}/${params.repo}`
  const id = params.id ?? ''
  const attempt = query.get('attempt') ?? undefined
  const r = useData(
    resource(
      `runs:ci-run:${repo}:${id}:${attempt ?? ''}`,
      (signal) => get<CIRunAnswer>(runRoute(id), { query: { repo, attempt }, signal }),
      { mirror: true, store: true },
    ),
  )
  const run = r.data.value?.run
  const open = run !== undefined && run.status !== 'completed'
  const reload = useMemo(() => () => r.reload(), [r])
  useFresh(repo, id, open && !attempt, reload)
  const now = useNow(open)
  useStateNews(run && githubMark(run.status, run.conclusion).word, run?.workflow ?? 'The run')
  return (
    <div class="pg">
      <PageHead
        title={run ? ciTitle(run) : 'CI run'}
        answer={run ? ciAnswer(run, now) : undefined}
        actions={run ? <Actions run={run} attempt={attempt} /> : undefined}
        crumb={[
          { to: 'runs', label: 'Runs' },
          { to: 'runs/all?chips=github', label: repo },
          ...(run?.item ? [{ to: `item/${run.item}`, label: run.item }] : []),
        ]}
      />
      <Loaded of={r}>
        {(answer) => <Body run={answer.run} chosen={query.get('job') ?? undefined} now={now} />}
      </Loaded>
      <RunDialogs />
    </div>
  )
}
