// The words and the strip of one CI run.
import type { CIJob, CIRunView } from '../../api/wire/ci'
import { duration, type StripBlock, type StripLane, type StripRange } from '../../ui/stripLayout'
import { stripRange } from './lanes'
import { githubMark, plural, repoName, time } from './model'

export function ciElapsed(run: CIRunView, now: number): number | undefined {
  if (run.status === 'completed') return run.durationS === undefined ? undefined : run.durationS * 1000
  const start = time(run.startedAt)
  return start === undefined ? undefined : now - start
}

const jobFailed = (job: CIJob) => githubMark(job.status, job.conclusion).state === 'fail'

export function ciTitle(run: CIRunView): string {
  const jobs = run.jobs ?? []
  const failed = jobs.filter(jobFailed).length
  const done = jobs.filter((j) => j.status === 'completed' || j.conclusion).length
  if (run.status === 'waiting') return 'This run waits for approval'
  if (run.status === 'in_progress') {
    if (failed) return `${plural(failed, 'job')} failed, ${jobs.length - done} to go`
    return jobs.length ? `${done} of ${plural(jobs.length, 'job')} done` : 'The run goes on'
  }
  if (run.status !== 'completed') return 'This run waits for a runner'
  if (run.conclusion === 'success')
    return jobs.length > 1 ? `All ${jobs.length} jobs passed` : 'The run passed'
  if (run.conclusion === 'failure')
    return failed ? `${failed} of ${plural(jobs.length, 'job')} failed` : 'The run failed'
  return `The run: ${githubMark(run.status, run.conclusion).word.toLowerCase()}`
}

export function ciAnswer(run: CIRunView, now: number): string {
  const what = `${run.workflow || run.name} on ${run.branch} in ${repoName(run.repo ?? '')}.`
  const ms = ciElapsed(run, now)
  if (ms === undefined) return what
  const usual = run.etaS && run.status !== 'completed' ? `, usually ${duration(run.etaS * 1000)}` : ''
  return `${what} ${duration(ms)}${usual}.`
}

// The job that shows: the chosen one, else one with a problem, else one that runs, else the first.
export function pickJob(jobs: CIJob[], chosen: string | undefined): CIJob | undefined {
  return (
    jobs.find((j) => j.id === chosen) ??
    jobs.find(jobFailed) ??
    jobs.find((j) => j.status === 'in_progress') ??
    jobs[0]
  )
}

export type JobStrip = { lanes: StripLane[]; blocks: StripBlock[]; range: StripRange }

// One lane for each job, one block for each step with a time. None when no step has a time.
export function jobStrip(jobs: CIJob[], now: number): JobStrip | undefined {
  const blocks = jobs.flatMap((job) =>
    (job.steps ?? []).flatMap((step, i): StripBlock[] => {
      const start = time(step.startedAt)
      if (start === undefined) return []
      const { state } = githubMark(step.status, step.conclusion)
      return [
        { id: `${job.id}:${i}`, lane: job.id, start, end: time(step.completedAt), state, label: step.name },
      ]
    }),
  )
  if (!blocks.length) return undefined
  const from = Math.min(...blocks.map((b) => b.start))
  const to = Math.max(...blocks.map((b) => b.end ?? now))
  return { lanes: jobs.map((j) => ({ id: j.id, label: j.name })), blocks, range: stripRange(from, to) }
}
