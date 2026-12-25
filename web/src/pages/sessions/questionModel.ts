// The question form as data: the picks, the answer and each text of a result.
import type { DaemonAnswerResult, KeepGoingPlan, QuestionRow, QuestionRowItem } from '../../api/wire/daemon'
import type { RunnerAnswer } from '../../api/wire/work-order'
import type { StatusKind } from '../../ui/StatusGlyph'

export type Pick = { choices: string[]; other: string }
export type Picks = Record<string, Pick>
export type AnswerItems = RunnerAnswer['items']

const EMPTY: Pick = { choices: [], other: '' }

// A pick of one option clears the text. A check box toggles.
export function choose(picks: Picks, item: QuestionRowItem, option: string): Picks {
  const old = picks[item.id] ?? EMPTY
  if (item.kind !== 'multi') return { ...picks, [item.id]: { choices: [option], other: '' } }
  const choices = old.choices.includes(option)
    ? old.choices.filter((c) => c !== option)
    : [...old.choices, option]
  return { ...picks, [item.id]: { ...old, choices } }
}

export function typed(picks: Picks, item: QuestionRowItem, other: string): Picks {
  const old = picks[item.id] ?? EMPTY
  const choices = item.kind === 'multi' || !other ? old.choices : []
  return { ...picks, [item.id]: { choices, other } }
}

// undefined while an item has no answer.
export function answers(items: QuestionRowItem[], picks: Picks): AnswerItems | undefined {
  const out: AnswerItems = []
  for (const item of items) {
    const { choices, other } = picks[item.id] ?? EMPTY
    const text = other.trim()
    if (!choices.length && !text) return undefined
    out.push({ id: item.id, choices, ...(text && { other: text }) })
  }
  return out
}

// The id that the daemon of the question gave. question.list gives "daemon:<machine>:<id>".
export function rawID(id: string): string {
  return id.startsWith('daemon:') ? id.split(':').slice(2).join(':') : id
}

export function findQuestion(list: QuestionRow[], id: string, machine?: string): QuestionRow | undefined {
  return list.find((q) => q.id === id || (q.machine === machine && rawID(q.id) === id))
}

// Own machine: the route of the daemon. Another machine: the action question.answer.
export function answerRequest(q: QuestionRow, items: AnswerItems, here: boolean) {
  const id = rawID(q.id)
  if (here) return { path: `/v1/questions/${encodeURIComponent(id)}/answer` as const, body: { id, items } }
  const answersOf = items.map((i) => [i.id, [...i.choices, ...(i.other ? [i.other] : [])]] as const)
  return {
    path: '/v1/actions/question.answer' as const,
    body: {
      args: {
        id: q.id,
        answers: Object.fromEntries(answersOf.map(([k, v]) => [k, v.length > 1 ? v : v[0]])),
      },
    },
  }
}

type Reply = Partial<DaemonAnswerResult> & {
  status?: string
  summary?: string
  error?: string
  data?: DaemonAnswerResult
}

export function answerResult(reply: Reply, status: number): DaemonAnswerResult {
  if (reply.result) return reply as DaemonAnswerResult
  if (reply.status === 'ok' && reply.data) return reply.data
  return { result: 'error', message: reply.summary ?? reply.error ?? reply.message ?? `HTTP ${status}` }
}

export function resultMark(out: DaemonAnswerResult): { state: StatusKind; word: string } {
  if (out.result === 'sent') return { state: 'pass', word: 'You answered' }
  if (out.result === 'alreadyAnswered') return { state: 'warn', word: 'Already answered' }
  if (out.result === 'gone') return { state: 'stop', word: 'The question is gone' }
  // form_changed and each other error give their text.
  return { state: 'fail', word: out.message || 'The answer failed.' }
}

export function givenText(items: QuestionRowItem[], given: AnswerItems): string {
  return items
    .map((item) => {
      const found = given.find((a) => a.id === item.id)
      return [...(found?.choices ?? []), ...(found?.other ? [found.other] : [])].join(', ')
    })
    .filter(Boolean)
    .join(' / ')
}

export function waitText(askedAt: string, now: number): string {
  const min = Math.floor((now - new Date(askedAt).getTime()) / 60_000)
  if (min < 1) return 'waits for less than a minute.'
  return `waits for ${min} ${min === 1 ? 'minute' : 'minutes'}.`
}

export function keepText(plan: KeepGoingPlan | undefined, now: number): string | undefined {
  if (plan?.state === 'held') return 'Keep going waits for you.'
  if (plan?.state !== 'planned' || !plan.answerAt) return undefined
  const left = Math.max(0, Math.ceil((new Date(plan.answerAt).getTime() - now) / 1000))
  const clock = `${Math.floor(left / 60)}:${String(left % 60).padStart(2, '0')}`
  return `Keep going answers "${plan.reply ?? 'Yes, continue.'}" in ${clock}`
}

export function denyText(expiresAt: string | undefined, now: number): string | undefined {
  if (!expiresAt) return undefined
  const min = Math.ceil((new Date(expiresAt).getTime() - now) / 60_000)
  return min > 0 ? `No answer in ${min} min is a deny.` : 'The time limit is reached.'
}

const TITLES: Record<string, string> = { enhance: 'Enhance asks', groom: 'Groom asks' }
export const titleOf = (kind: string | undefined) => TITLES[kind ?? ''] ?? 'The session asks'

const RUNTIMES: Record<string, string> = { orca: 'Orca', oversire: 'OverSire' }
export const runtimeName = (id: string | undefined) => RUNTIMES[id ?? ''] ?? id ?? 'the terminal'
