// The numbers and dates of the Insights pages, as text.

const grouped = new Intl.NumberFormat('en-US', { maximumFractionDigits: 0 })
export const int = (x: number) => grouped.format(x)
export const one = (x: number) => x.toFixed(1)
export const percent = (x: number) => `${Math.round(x * 100)}%`
export const plural = (n: number, noun: string) => `${int(n)} ${noun}${n === 1 ? '' : 's'}`

const long: Intl.DateTimeFormatOptions = { day: 'numeric', month: 'long' }
const utcDay = new Intl.DateTimeFormat('en-GB', { ...long, timeZone: 'UTC' })

// "2026-12-02" or a time of a UTC day → "2 December".
export const day = (iso: string) => utcDay.format(new Date(iso))
// A time of an event, in the zone of the browser: "2 December".
export const localDay = (iso: string) => new Intl.DateTimeFormat('en-GB', long).format(new Date(iso))
export const localTime = (iso: string) =>
  new Intl.DateTimeFormat('en-GB', { ...long, hour: '2-digit', minute: '2-digit' }).format(new Date(iso))

// 41 → "41 s", 180 → "3 min", 5400 → "1.5 h".
export function span(secs: number): string {
  const s = Math.max(0, secs)
  if (s < 1) return `${s.toFixed(1)} s`
  if (s < 60) return `${Math.round(s)} s`
  if (s < 3600) return `${Math.round(s / 60)} min`
  return `${one(s / 3600).replace('.0', '')} h`
}

// 160 → "2:40", 3725 → "1:02:05".
export function clock(secs: number): string {
  const s = Math.round(secs)
  const two = (n: number) => String(n).padStart(2, '0')
  const tail = two(s % 60)
  return s >= 3600
    ? `${Math.floor(s / 3600)}:${two(Math.floor(s / 60) % 60)}:${tail}`
    : `${Math.floor(s / 60)}:${tail}`
}

export function tokens(n: number): string {
  if (n < 1000) return int(n)
  if (n < 999_500) return `${(n / 1e3).toFixed(0)}K`
  if (n < 999_950_000) return `${(n / 1e6).toFixed(1)}M`
  return `${(n / 1e9).toFixed(1)}B`
}

export function usd(x: number): string {
  if (x <= 0) return '$0'
  if (x < 0.01) return '<$0.01'
  if (x >= 1000) return `$${int(x)}`
  return `$${x.toFixed(2).replace('.00', '')}`
}

// The part of a whole, from 0 to 1.
export function share(part: number): string {
  const p = part * 100
  if (p <= 0) return '0%'
  if (p < 1) return '<1%'
  if (p >= 99.95) return '100%'
  return p >= 96 ? `${p.toFixed(1)}%` : `${Math.round(p)}%`
}

export type Change = 'percent' | 'points' | 'plain'
export type Delta = { text: string; spoken: string; tone?: 'pass' | 'fail' | undefined }

// The change of a number against the period before. A rise or a fall has a tone only when one of them is bad.
export function delta(
  now: number,
  was: number,
  o: { change?: Change; upIsBad?: boolean; format?: (x: number) => string } = {},
): Delta {
  const { change = 'percent', upIsBad, format = int } = o
  const diff = now - was
  const before = `was ${format(was)}`
  const same =
    change === 'points' ? Math.abs(diff) < 0.005 : Math.abs(diff) < 0.0001 * Math.max(1, Math.abs(was))
  if (same) return { text: `= same · ${before}`, spoken: `same as before, ${before}` }
  const up = diff > 0
  const amount =
    change === 'points'
      ? `${Math.round(Math.abs(diff) * 100)} pts`
      : change === 'percent' && was > 0
        ? `${Math.round((Math.abs(diff) / was) * 100)}%`
        : ''
  return {
    text: `${up ? '▲' : '▼'} ${amount && `${amount} · `}${before}`,
    spoken: `${up ? 'up' : 'down'} ${amount && `${amount}, `}${before}`,
    tone: upIsBad === undefined ? undefined : upIsBad === up ? 'fail' : 'pass',
  }
}

// The answer line of the overview.
export function ciAnswer(minutes: number, was: number, previousDays: number, newFindings: number): string {
  const diff = was > 0 ? Math.round((Math.abs(minutes - was) / was) * 100) : 0
  const used =
    !previousDays || was <= 0
      ? `CI used ${plural(Math.round(minutes), 'minute')}.`
      : diff === 0
        ? 'CI used the same minutes.'
        : `CI used ${diff}% ${minutes < was ? 'fewer' : 'more'} minutes.`
  const found = newFindings ? `${plural(newFindings, 'new finding')}.` : 'No new findings.'
  return `${used} ${found}`
}

// What the changes compare with.
export function periodText(days: number, previousDays: number): string {
  if (previousDays >= days) return `The last ${days} days, compared with the ${days} days before.`
  if (!previousDays) return `The last ${days} days. No data for the ${days} days before.`
  return `The last ${days} days. Only ${previousDays} of the ${days} days before have data.`
}

const TRIGGERS: Record<string, [string, string]> = {
  pull_request: ['pull request', 'PR'],
  pull_request_target: ['pull request target', 'PR target'],
  workflow_dispatch: ['manual dispatch', 'manual'],
  repository_dispatch: ['repo dispatch', 'repo dispatch'],
}

export const trigger = (event: string, short = false) =>
  TRIGGERS[event]?.[short ? 1 : 0] ?? event.replaceAll('_', ' ')
