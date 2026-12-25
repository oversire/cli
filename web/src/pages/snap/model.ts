// The logic of the Snap basket pages: the areas of a picture, the edit history and the save queue.

import type { SnapBasket, SnapMark, SnapRect, SnapSet, SnapShot, SnapShotEdit } from '../../api/wire/snap'

export type Point = { x: number; y: number }
export type Size = { width: number; height: number }

// The smallest box that a drag or a key makes.
const SMALLEST = 8

const between = (v: number, low: number, high: number) => Math.min(Math.max(v, low), high)

// The part of a picture that shows.
export const areaOf = (size: Size, crop?: SnapRect): SnapRect =>
  crop ?? { x: 0, y: 0, w: size.width, h: size.height }

// The rectangle of two corners, cut to the area.
export function span(a: Point, b: Point, of: SnapRect): SnapRect {
  const x = between(Math.round(Math.min(a.x, b.x)), of.x, of.x + of.w)
  const y = between(Math.round(Math.min(a.y, b.y)), of.y, of.y + of.h)
  const right = between(Math.round(Math.max(a.x, b.x)), of.x, of.x + of.w)
  const bottom = between(Math.round(Math.max(a.y, b.y)), of.y, of.y + of.h)
  return { x, y, w: right - x, h: bottom - y }
}

export const small = (r: SnapRect) => r.w < SMALLEST || r.h < SMALLEST

// Moves r and keeps its size in the area.
export function moved(r: SnapRect, dx: number, dy: number, of: SnapRect): SnapRect {
  return {
    ...r,
    x: between(Math.round(r.x + dx), of.x, of.x + of.w - r.w),
    y: between(Math.round(r.y + dy), of.y, of.y + of.h - r.h),
  }
}

export function sized(r: SnapRect, dw: number, dh: number, of: SnapRect): SnapRect {
  const low = (max: number) => Math.min(SMALLEST, max)
  return {
    ...r,
    w: between(Math.round(r.w + dw), low(of.x + of.w - r.x), of.x + of.w - r.x),
    h: between(Math.round(r.h + dh), low(of.y + of.h - r.y), of.y + of.h - r.y),
  }
}

const ARROWS: Record<string, [number, number]> = {
  ArrowLeft: [-1, 0],
  ArrowRight: [1, 0],
  ArrowUp: [0, -1],
  ArrowDown: [0, 1],
}

// An arrow moves r. With Shift it changes the size. With Alt the step is one pixel.
export function nudged(
  r: SnapRect,
  e: { key: string; shiftKey: boolean; altKey: boolean },
  of: SnapRect,
): SnapRect | undefined {
  const arrow = ARROWS[e.key]
  if (!arrow) return undefined
  const step = e.altKey ? 1 : Math.max(1, Math.round(Math.max(of.w, of.h) / 100))
  const [dx, dy] = [arrow[0] * step, arrow[1] * step]
  return e.shiftKey ? sized(r, dx, dy, of) : moved(r, dx, dy, of)
}

// A box in the middle of the area, for the keyboard.
export function middle(of: SnapRect, part = 0.3): SnapRect {
  const w = Math.max(Math.round(of.w * part), Math.min(SMALLEST, of.w))
  const h = Math.max(Math.round(of.h * part), Math.min(SMALLEST, of.h))
  return { x: of.x + Math.round((of.w - w) / 2), y: of.y + Math.round((of.h - h) / 2), w, h }
}

// The picture pixel below a point of the window. box is the place of the area on the screen.
export function toPicture(
  client: Point,
  box: { left: number; top: number; width: number; height: number },
  area: SnapRect,
): Point {
  return {
    x: area.x + ((client.x - box.left) / box.width) * area.w,
    y: area.y + ((client.y - box.top) / box.height) * area.h,
  }
}

// The place of r in the area, as CSS percentages.
export function placed(r: SnapRect, area: SnapRect) {
  const pct = (v: number, of: number) => `${(v / of) * 100}%`
  return {
    left: pct(r.x - area.x, area.w),
    top: pct(r.y - area.y, area.h),
    width: pct(r.w, area.w),
    height: pct(r.h, area.h),
  }
}

// One key order, so two equal edits give the same JSON.
function shotEdit(id: string, note: string, crop: SnapRect | undefined, marks: SnapMark[]): SnapShotEdit {
  return { id, ...(note && { note }), ...(crop && { crop }), marks }
}

const mark = (rect: SnapRect, note = ''): SnapMark => ({ rect, ...(note && { note }) })

export const editOf = (s: SnapShot | SnapShotEdit): SnapShotEdit =>
  shotEdit(
    s.id,
    s.note ?? '',
    s.crop,
    s.marks.map((m) => mark(m.rect, m.note)),
  )

export const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)

// The changes of one screenshot.
export const Edit = {
  note: (e: SnapShotEdit, note: string) => shotEdit(e.id, note, e.crop, e.marks),
  add: (e: SnapShotEdit, rect: SnapRect) => shotEdit(e.id, e.note ?? '', e.crop, [...e.marks, mark(rect)]),
  move: (e: SnapShotEdit, at: number, rect: SnapRect) =>
    shotEdit(
      e.id,
      e.note ?? '',
      e.crop,
      e.marks.map((m, i) => (i === at ? mark(rect, m.note) : m)),
    ),
  label: (e: SnapShotEdit, at: number, note: string) =>
    shotEdit(
      e.id,
      e.note ?? '',
      e.crop,
      e.marks.map((m, i) => (i === at ? mark(m.rect, note) : m)),
    ),
  drop: (e: SnapShotEdit, at: number) =>
    shotEdit(
      e.id,
      e.note ?? '',
      e.crop,
      e.marks.filter((_, i) => i !== at),
    ),
  // A crop cuts the marks, as the daemon does. A crop of the whole picture is no crop.
  crop: (e: SnapShotEdit, size: Size, crop: SnapRect | undefined) => {
    const full = areaOf(size)
    const next = crop && !same(crop, full) ? crop : undefined
    const area = next ?? full
    const marks = e.marks.flatMap((m) => {
      const { x, y, w, h } = m.rect
      const rect = span({ x, y }, { x: x + w, y: y + h }, area)
      return rect.w > 0 && rect.h > 0 ? [mark(rect, m.note)] : []
    })
    return shotEdit(e.id, e.note ?? '', next, marks)
  },
}

// The screenshots of a basket in their order, as the user edits them.
export type Draft = SnapShotEdit[]

export const draftOf = (shots: SnapShot[]): Draft => shots.map(editOf)

export const change = (draft: Draft, id: string, fn: (e: SnapShotEdit) => SnapShotEdit): Draft =>
  draft.map((e) => (e.id === id ? fn(e) : e))

// Moves a screenshot by places in the order.
export function reorder(draft: Draft, id: string, by: number): Draft {
  const from = draft.findIndex((e) => e.id === id)
  const to = between(from + by, 0, draft.length - 1)
  const out = [...draft]
  const [one] = out.splice(from, 1)
  if (from < 0 || !one) return draft
  out.splice(to, 0, one)
  return out
}

// Joins the edits of the user with a newer load. base is the load before. A screenshot that changed on the
// daemon takes the new values. A new screenshot goes to the end.
export function rebase(draft: Draft, base: SnapShot[], next: SnapShot[]): Draft {
  const before = new Map(base.map((s) => [s.id, editOf(s)]))
  const after = new Map(next.map((s) => [s.id, editOf(s)]))
  const kept = draft.flatMap((mine) => {
    const theirs = after.get(mine.id)
    if (!theirs) return []
    return [same(theirs, before.get(mine.id)) ? mine : theirs]
  })
  const added = next.filter((s) => !draft.some((e) => e.id === s.id) && !before.has(s.id))
  return [...kept, ...added.map(editOf)]
}

// The undo and redo steps. Changes with the same tag, for example the letters of one note, are one step.
export class History {
  constructor(
    readonly now: Draft,
    private readonly past: Draft[] = [],
    private readonly future: Draft[] = [],
    private readonly tag?: string,
  ) {}

  get canUndo() {
    return this.past.length > 0
  }

  get canRedo() {
    return this.future.length > 0
  }

  change(next: Draft, tag?: string): History {
    if (same(next, this.now)) return this
    const joined = tag !== undefined && tag === this.tag
    return new History(next, joined ? this.past : [...this.past, this.now], [], tag)
  }

  undo(): History {
    const last = this.past.at(-1)
    return last ? new History(last, this.past.slice(0, -1), [this.now, ...this.future]) : this
  }

  redo(): History {
    const [next, ...rest] = this.future
    return next ? new History(next, [...this.past, this.now], rest) : this
  }
}

// Sends one save at a time. Each save has the revision of the answer before it.
export class Saver {
  private tail: Promise<unknown> = Promise.resolve()

  constructor(
    private revision: number,
    private readonly put: (body: SnapSet) => Promise<SnapBasket>,
  ) {}

  // Tells the saver about a load. It gives true when the daemon has a change that is not from this saver.
  seen(revision: number): boolean {
    if (revision <= this.revision) return false
    this.revision = revision
    return true
  }

  save(project: string, shots: Draft): Promise<SnapBasket> {
    const run = this.tail.then(async () => {
      const basket = await this.put({ revision: this.revision, project, shots })
      this.revision = basket.revision
      return basket
    })
    this.tail = run.catch(() => undefined)
    return run
  }
}

export const shotsText = (n: number) => (n === 1 ? '1 screenshot' : `${n} screenshots`)

export const basketTitle = (b: SnapBasket) => `${b.project || 'No project'}, ${shotsText(b.shots.length)}`

// The first words that tell a basket from another one.
export function basketWords(b: SnapBasket): string {
  const notes = b.shots.flatMap((s) => [s.note, ...s.marks.map((m) => m.note)])
  const windows = b.shots.flatMap((s) => [s.title, s.app])
  return [...notes, ...windows].find(Boolean)?.split('\n')[0] ?? 'No note'
}

const WHY = {
  window: 'A window names this project.',
  last: 'This is the project of the last basket.',
  picked: 'You picked this project.',
} as const

export const whyText = (b: SnapBasket) => (b.why ? WHY[b.why] : 'A ticket needs a project.')

// The other projects that the windows of the screenshots name.
export function otherGuesses(project: string, shots: SnapShot[]): string[] {
  return [...new Set(shots.flatMap((s) => (s.guess && s.guess !== project ? [s.guess] : [])))]
}

// The size that fits in a square of max pixels.
export function scaled({ width, height }: Size, max: number): Size {
  const scale = Math.min(1, max / Math.max(width, height))
  return { width: Math.round(width * scale), height: Math.round(height * scale) }
}
