// The texts of the changes that the tracker does not have yet.
import type { RefusedChange, Unsent } from '../../api/wire/work'
import { dayTime, duration } from './item'

// A field of an item or of an epic.
export type UnsentField =
  | 'status'
  | 'priority'
  | 'assignees'
  | 'labels'
  | 'title'
  | 'body'
  | 'parent'
  | 'startDate'
  | 'dueDate'
  | 'estimate'
  | 'epic'
  | 'relations'
  | 'links'
  | 'files'
  | 'goal'
  | 'targetDate'
  | 'health'

// The name of the tracker, when it does not have the field yet.
export const unsentAt = (unsent: Unsent | undefined, field: UnsentField): string | undefined =>
  unsent?.fields?.includes(field) ? unsent.tracker : undefined

export const waitingTitle = ({ count, tracker }: Unsent): string =>
  `${count} ${count === 1 ? 'change is' : 'changes are'} not in ${tracker} yet`

// The time of the oldest change, and of the next try. A time of a different day has its date.
export function waitingLine({ since, nextTry }: Unsent, now: Date): string {
  const out: string[] = []
  if (since) {
    const at = new Date(since)
    const today = at.toDateString() === now.toDateString()
    const time = () => at.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
    out.push(`Since ${today ? time() : dayTime(since)}.`)
  }
  if (nextTry) {
    const left = Date.parse(nextTry) - now.getTime()
    out.push(left > 0 ? `Next try in ${duration(left)}.` : 'It tries now.')
  }
  return out.join(' ')
}

export const refusedTitle = (tracker: string): string => `${tracker} refused a change`

export const refusedLine = ({ text, now }: RefusedChange): string =>
  now ? `Change: ${text}. ${now}` : `Change: ${text}.`

// The titles of the boxes. They have no time, so the countdown is silent.
const boxTitles = (u: Unsent | undefined): string =>
  u
    ? [
        ...(u.count > 0 ? [waitingTitle(u)] : []),
        ...(u.refused ?? []).map((r) => `${refusedTitle(u.tracker)}: ${r.text}`),
      ].join('. ')
    : ''

// What the live region tells when a box comes, changes or goes. Undefined when the boxes are the same.
export function unsentNews(was: Unsent | undefined, now: Unsent | undefined): string | undefined {
  const text = boxTitles(now)
  if (text === boxTitles(was)) return undefined
  return text || `No change waits for ${was?.tracker}`
}
