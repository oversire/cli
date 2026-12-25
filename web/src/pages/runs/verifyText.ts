// The words of one Verify run.
import type { VerifyRun, VerifySpan } from '../../api/wire/verify-run'
import { duration } from '../../ui/stripLayout'
import { plural, repoName, time } from './model'

export type Unit = { name: string; state: VerifySpan['state'] | 'waits'; ms?: number | undefined }

// The parts of a run: from the spans, else from the test map.
export function units(run: VerifyRun, spans: VerifySpan[]): Unit[] {
  if (spans.length) return spans.map((s) => ({ name: s.name, state: s.state, ms: s.durationMs }))
  return (run.selection?.units ?? []).map((u) => ({
    name: u.name || u.key,
    state: u.state === 'run' || u.state === 'suspect' ? 'waits' : u.state,
  }))
}

export type Tally = { passed: number; cached: number; failed: number; running: number; done: number }

export function tally(list: Unit[]): Tally {
  const of = (state: Unit['state']) => list.filter((u) => u.state === state).length
  const [passed, cached, failed, running] = [of('passed'), of('cached'), of('failed'), of('running')]
  return { passed, cached, failed, running, done: passed + cached + failed + of('skipped') }
}

export function unitWord(run: VerifyRun, list: Unit[]): [one: string, many: string] {
  const command = run.command ?? ''
  if (/\bvitest\b/.test(command) || list.some((u) => /\.[cm]?[jt]sx?$/.test(u.name))) return ['file', 'files']
  if (/\bgo (test|vet|build)\b/.test(command) || run.tool.startsWith('go')) return ['package', 'packages']
  if (/\b(swift|xcodebuild)\b/.test(command)) return ['suite', 'suites']
  return ['part', 'parts']
}

// The units that the run has in total. Only a test map gives it, and a full run of it can have more lines.
export function total(run: VerifyRun, list: Unit[]): number | undefined {
  const known = run.selection?.units?.length
  return known === undefined ? undefined : Math.max(known, list.length)
}

export function progress(run: VerifyRun, list: Unit[]): string {
  const t = tally(list)
  const of = total(run, list)
  const [one, many] = unitWord(run, list)
  if (of !== undefined) return `${t.done} of ${plural(of, one, many)} done`
  return t.done ? `${plural(t.done, one, many)} done` : ''
}

const sentence = (text: string) => text.replace(/\.$/, '')

function running(run: VerifyRun, list: Unit[], now: number): string {
  if (run.stall) return `No output for ${duration(now - Date.parse(run.stall.since))}`
  const t = tally(list)
  const of = total(run, list)
  if (t.failed) {
    const [one, many] = unitWord(run, list)
    const left = of === undefined ? '' : `, ${of - t.done} to go`
    return `${plural(t.failed, one, many)} failed${left}`
  }
  return progress(run, list) || 'The run goes on'
}

function ended(run: VerifyRun, list: Unit[]): string {
  const t = tally(list)
  const [one, many] = unitWord(run, list)
  if (run.state === 'passed') {
    const n = total(run, list) ?? t.done
    return n > 1 ? `All ${n} ${many} passed` : 'The run passed'
  }
  if (run.state === 'failed') {
    if (t.failed) return `${plural(t.failed, one, many)} failed`
    return run.failedTests?.length ? `${plural(run.failedTests.length, 'test')} failed` : 'The run failed'
  }
  const fallback = {
    cancelled: 'The run was stopped',
    timedOut: 'The run timed out',
    error: 'The run has an error',
  }
  return sentence(run.reason ?? fallback[run.state as keyof typeof fallback])
}

export function verifyTitle(run: VerifyRun, list: Unit[], now: number): string {
  if (run.state === 'queued') return `This run waits for a slot on ${run.machine}`
  return run.state === 'running' ? running(run, list, now) : ended(run, list)
}

export function elapsed(run: VerifyRun, now: number): number {
  if (run.durationMs !== undefined) return run.durationMs
  const start = time(run.startedAt)
  return start === undefined ? 0 : (time(run.endedAt) ?? now) - start
}

// "0:17 of about 0:40".
export function clock(run: VerifyRun, now: number): string {
  if (run.state === 'queued') return `waits ${duration(now - Date.parse(run.queuedAt))}`
  const usual = run.usualMs && run.state === 'running' ? ` of about ${duration(run.usualMs)}` : ''
  return `${duration(elapsed(run, now))}${usual}`
}

function against(ms: number, usual: number | undefined): string {
  if (!usual) return ''
  const diff = ms - usual
  if (Math.abs(diff) < 1000) return ', the usual time'
  return `, ${duration(Math.abs(diff))} ${diff < 0 ? 'less' : 'more'} than usual`
}

export function verifyAnswer(run: VerifyRun, now: number): string {
  const what = `${run.command || run.tool} in ${repoName(run.repo)} on ${run.machine}.`
  if (run.state === 'queued') return `${what} ${run.reason ?? ''}`.trim()
  const ms = elapsed(run, now)
  if (run.state !== 'running') return `${what} It took ${duration(ms)}${against(ms, run.usualMs)}.`
  const usual = run.usualMs ? `, usually ${duration(run.usualMs)}` : ''
  return `${what} ${duration(ms)}${usual}.`
}

export function slowest(list: Unit[], n = 5): Unit[] {
  return list
    .filter((u) => u.ms)
    .sort((a, b) => (b.ms ?? 0) - (a.ms ?? 0))
    .slice(0, n)
}

const quote = (text: string) => (/^[\w./~-]+$/.test(text) ? text : `'${text.replaceAll("'", "'\\''")}'`)

export function copyCommand(run: VerifyRun): string {
  const flags = run.full ? '--fresh --full' : '--fresh'
  return `cd ${quote(run.fromDir ?? run.dir ?? '.')} && oversire verify ${flags} -- ${run.command}`
}
