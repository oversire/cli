// The pure part of the Timeline tab, and the time axis of the charts.
import { day } from './model'

export type Gap = { x: number; ms: number }
export type Scale = { from: number; to: number; x(at: number): number; gaps: Gap[] } // x is 0 to 1

const GAP = 0.012 // the width of a gap on the axis
const HOUR = 3_600_000
const STEPS = [1, 3, 6, 12, 24, 168] // hours
const APART = 50 // px between two labels

export type Tick = { x: number; label: string; day: boolean }

// The labels of the axis. The first label of a new day shows the date.
export function ticks(scale: Scale, width: number): Tick[] {
  const gaps = scale.gaps.reduce((sum, g) => sum + g.ms, 0)
  const perMs = (width * (1 - scale.gaps.length * GAP)) / Math.max(1, scale.to - scale.from - gaps)
  const hours = STEPS.find((h) => h * HOUR * perMs >= APART) ?? 168
  const out: Tick[] = []
  let last: { px: number; date: string } | undefined
  const at = new Date(scale.from)
  at.setHours(0, 0, 0, 0)
  for (; at.getTime() <= scale.to; advance(at, hours)) {
    if (at.getTime() < scale.from) continue
    const x = scale.x(at.getTime())
    const px = x * width
    if (last && px - last.px < APART) continue
    if (scale.gaps.some((g) => x > g.x && x < g.x + GAP)) continue
    const date = at.toDateString()
    const midnight = at.getHours() === 0
    const newDay = midnight || (!!last && last.date !== date)
    const clock = at.toTimeString().slice(0, 5)
    out.push({ x, label: newDay ? day(at.toISOString()) : clock, day: newDay })
    last = { px, date }
  }
  return out
}

// Local time, so a change to summer time does not move the labels.
function advance(at: Date, hours: number) {
  if (hours < 24) at.setHours(at.getHours() + hours)
  else at.setDate(at.getDate() + hours / 24)
}
