// What a person sends to an agent about a failed run. It holds no log text.
import type { CIFailureView, CIRunView } from '../../api/wire/ci'
import type { VerifyRun } from '../../api/wire/verify-run'
import { repoName } from './model'

export type Fix = { item: string | undefined; text: string }

const MOST = 10

function compose(item: string | undefined, run: string, failed: string[], log: string): Fix {
  const names = failed.slice(0, MOST).map((n) => `- ${n}`)
  if (failed.length > MOST) names.push(`and ${failed.length - MOST} more.`)
  const list = names.length ? ['Failed:', ...names, ''] : []
  return {
    item,
    text: ['Fix this failed run.', '', `Run: ${run}`, ...list, `Read the log: ${log}`].join('\n'),
  }
}

export function verifyFix(run: VerifyRun): Fix {
  const what = `${run.command || run.tool} in ${repoName(run.repo)} on ${run.machine} (Verify ${run.id})`
  return compose(run.item, what, run.failedTests ?? [], `oversire verify show ${run.id} --log`)
}

export function ciFix(run: CIRunView, failures: CIFailureView[]): Fix {
  const repo = run.repo ?? ''
  const what = `${run.workflow || run.name} on ${run.branch} in ${repo} (CI run ${run.id}, attempt ${run.attempt})`
  const job = failures[0]?.jobId
  const log = job
    ? `oversire ci logs ${job} --repo ${repo}`
    : `oversire ci logs ${run.id} --failed --repo ${repo}`
  const failed = failures.map((f) => (f.step ? `${f.job} / ${f.step}` : f.job))
  return compose(run.item, what, failed, log)
}

export type SessionRow = { key?: string; state: string }

const LIVE = ['starting', 'working', 'waiting', 'limited', 'needsInput']

export function hasSession(sessions: SessionRow[], item: string | undefined): boolean {
  return Boolean(item) && sessions.some((s) => s.key === item && LIVE.includes(s.state))
}
