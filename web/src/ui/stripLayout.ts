// The layout of lanes in time. Times are epoch milliseconds, places are pixels.
import type { StatusKind } from './StatusGlyph'

export type StripLane = { id: string; label: string }
export type StripBlock = {
  id: string
  lane: string
  start: number
  end?: number | undefined // none: the block goes on, and it ends at now
  usualEnd?: number | undefined
  state: StatusKind
  label: string
}
export type StripMark = { at: number; label: string }
export type StripRange = { from: number; to: number } | 'live'

export type StripInput = {
  lanes: StripLane[]
  blocks: StripBlock[]
  marks?: StripMark[] | undefined
  range: StripRange
  width: number
  now: number
}

type Place = { left: number; label: string }
export type PlacedBlock = StripBlock & {
  row: number // the index of the lane
  top: number
  left: number
  width: number
  size: 'full' | 'sm' | 'xs'
  ghost?: { left: number; width: number } // the rest up to the usual end
}
export type StripLayout = {
  height: number
  lanes: (StripLane & { top: number })[]
  blocks: PlacedBlock[] // by lane, then by start
  ticks: Place[]
  marks: Place[]
  now: number | undefined
}

export const STRIP_HEAD = 24
export const STRIP_LANE = 28
export const STRIP_GAP = 4

const LIVE_PX_S = 3
const LIVE_NOW = 0.76 // the now-line, as a part of the width
const TICK_PX = 80 // the least room between two ticks
const MIN = 60_000
const DAY = 86_400_000
const STEPS = [1000, 5000, 15_000, 30_000, MIN, 2 * MIN, 5 * MIN, 10 * MIN, 15 * MIN, 30 * MIN].concat(
  [1, 2, 6, 12, 24].map((h) => h * 60 * MIN),
)

type Scale = { from: number; to: number; px: number; x(time: number): number }

// px is the width of one millisecond.
function scale({ range, width, now }: StripInput): Scale {
  if (range === 'live') {
    const px = LIVE_PX_S / 1000
    const at = LIVE_NOW * width
    return {
      px,
      from: now - at / px,
      to: now + (width - at) / px,
      // The division comes last, so whole seconds give whole pixels.
      x: (time) => at + ((time - now) * LIVE_PX_S) / 1000,
    }
  }
  const px = width / Math.max(1, range.to - range.from)
  return { ...range, px, x: (time) => (time - range.from) * px }
}

function clock(time: number, step: number): string {
  if (step >= DAY) return new Date(time).toLocaleDateString([], { month: 'short', day: 'numeric' })
  const parts: Intl.DateTimeFormatOptions = { hour: '2-digit', minute: '2-digit' }
  if (step < MIN) parts.second = '2-digit'
  return new Date(time).toLocaleTimeString([], parts)
}

// Live: the minutes before now. A fixed range: round times of the clock.
function ticksOf(input: StripInput, s: Scale): Place[] {
  const out: Place[] = []
  if (input.range === 'live') {
    for (let n = 1; s.x(input.now - n * MIN) >= 0; n++) {
      out.push({ left: s.x(input.now - n * MIN), label: `${n} min` })
    }
    return out
  }
  const step = STEPS.find((v) => v * s.px >= TICK_PX) ?? Math.ceil(TICK_PX / s.px / DAY) * DAY
  const zone = new Date(s.from).getTimezoneOffset() * MIN
  for (let t = Math.ceil((s.from - zone) / step) * step + zone; t <= s.to; t += step) {
    out.push({ left: s.x(t), label: clock(t, step) })
  }
  return out
}

function place(b: StripBlock, row: number, input: StripInput, s: Scale): PlacedBlock | undefined {
  const x0 = s.x(b.start)
  const x1 = s.x(Math.max(b.start, b.end ?? input.now))
  if (x1 < 0 || x0 >= input.width) return undefined
  const left = Math.max(0, x0)
  const right = Math.min(input.width, x1)
  const width = Math.max(3, right - left - 2)
  const out: PlacedBlock = {
    ...b,
    row,
    top: STRIP_HEAD + row * (STRIP_LANE + STRIP_GAP),
    left,
    width,
    size: width < 24 ? 'xs' : width < 52 ? 'sm' : 'full',
  }
  if (b.end === undefined && b.usualEnd !== undefined) {
    const rest = Math.min(input.width, s.x(b.usualEnd)) - right
    if (rest > 0) out.ghost = { left: right, width: rest }
  }
  return out
}

export function layoutStrip(input: StripInput): StripLayout {
  const lanes = input.lanes.map((l, i) => ({ ...l, top: STRIP_HEAD + i * (STRIP_LANE + STRIP_GAP) }))
  const height = STRIP_HEAD + lanes.length * (STRIP_LANE + STRIP_GAP)
  if (input.width <= 0) return { height, lanes, blocks: [], ticks: [], marks: [], now: undefined }
  const s = scale(input)
  const blocks = input.blocks
    .flatMap((b) => {
      const row = input.lanes.findIndex((l) => l.id === b.lane)
      return (row < 0 ? undefined : place(b, row, input, s)) ?? []
    })
    .sort((a, b) => a.row - b.row || a.start - b.start)
  const inside = (time: number) => time >= s.from && time <= s.to
  return {
    height,
    lanes,
    blocks,
    ticks: ticksOf(input, s),
    marks: (input.marks ?? []).filter((m) => inside(m.at)).map((m) => ({ left: s.x(m.at), label: m.label })),
    now: inside(input.now) ? s.x(input.now) : undefined,
  }
}

// "1:05" or "2:01:05".
export function duration(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000))
  const two = (n: number) => String(n).padStart(2, '0')
  const [h, m] = [Math.floor(s / 3600), Math.floor(s / 60) % 60]
  return h ? `${h}:${two(m)}:${two(s % 60)}` : `${m}:${two(s % 60)}`
}
