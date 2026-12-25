import { useEffect, useRef, useState } from 'preact/hooks'
import type { SnapRect, SnapShot, SnapShotEdit } from '../../api/wire/snap'
import { Button } from '../../ui/Button'
import {
  areaOf,
  Edit,
  middle,
  moved,
  nudged,
  type Point,
  placed,
  sized,
  small,
  span,
  toPicture,
} from './model'

export type Mode = 'none' | 'box' | 'crop'

type Props = {
  shot: SnapShot // the size of the picture
  edit: SnapShotEdit
  url: string | undefined
  mode: Mode
  onMode(mode: Mode): void
  onEdit(next: SnapShotEdit, tag?: string): void
  onDropped(): void // the focus box is gone
  readOnly?: boolean
}

// What a pointer drags: a new rectangle, a box or the crop frame, or the corner of one of them.
type Drag = { what: 'new' | 'frame' | number; corner: boolean; from: Point; start: SnapRect; now: SnapRect }

function dragged(d: Drag, to: Point, area: SnapRect): SnapRect {
  if (d.what === 'new') return span(d.from, to, area)
  const [dx, dy] = [to.x - d.from.x, to.y - d.from.y]
  return d.corner ? sized(d.start, dx, dy, area) : moved(d.start, dx, dy, area)
}

// The picture with its numbered boxes. A crop shows only its area, as the ticket does.
export function Picture({ shot, edit, url, mode, onMode, onEdit, onDropped, readOnly }: Props) {
  const area = areaOf(shot, edit.crop)
  const figure = useRef<HTMLElement>(null)
  const [drag, setDrag] = useState<Drag>()
  const [frame, setFrame] = useState<SnapRect>()
  const cropping = mode === 'crop'

  useEffect(() => {
    setFrame(cropping ? middle(area, 0.9) : undefined)
  }, [cropping, shot.id])

  const at = (e: PointerEvent): Point => {
    const box = figure.current?.getBoundingClientRect() ?? { left: 0, top: 0, width: 1, height: 1 }
    return toPicture({ x: e.clientX, y: e.clientY }, box, area)
  }

  function down(e: PointerEvent, what: Drag['what'], start: SnapRect, corner = false) {
    if (readOnly || e.button !== 0 || (what === 'new' && mode === 'none')) return
    e.preventDefault()
    e.stopPropagation()
    figure.current?.setPointerCapture(e.pointerId)
    if (typeof what === 'number') figure.current?.querySelector<HTMLElement>(`[data-mark="${what}"]`)?.focus()
    setDrag({ what, corner, from: at(e), start, now: start })
  }

  function commit(d: Drag) {
    if (d.what === 'frame' || (d.what === 'new' && cropping)) {
      if (!small(d.now)) setFrame(d.now)
    } else if (d.what !== 'new') {
      onEdit(Edit.move(edit, d.what, d.now))
    } else if (!small(d.now)) {
      onEdit(Edit.add(edit, d.now))
      onMode('none')
    }
  }

  function markKey(e: KeyboardEvent, i: number, rect: SnapRect) {
    if (readOnly) return
    const next = nudged(rect, e, area)
    if (next) onEdit(Edit.move(edit, i, next), `mark:${edit.id}:${i}`)
    else if (e.key === 'Delete' || e.key === 'Backspace') {
      onEdit(Edit.drop(edit, i))
      onDropped()
    } else return
    e.preventDefault()
  }

  function apply(rect: SnapRect) {
    onEdit(Edit.crop(edit, shot, rect))
    onMode('none')
  }

  function frameKey(e: KeyboardEvent, rect: SnapRect) {
    const next = nudged(rect, e, area)
    if (next) setFrame(next)
    else if (e.key === 'Enter') apply(rect)
    else if (e.key === 'Escape') onMode('none')
    else return
    e.preventDefault()
  }

  const shown = (what: Drag['what'], rect: SnapRect) => (drag?.what === what ? drag.now : rect)
  const framed = drag?.what === 'new' && cropping ? drag.now : frame && shown('frame', frame)

  return (
    <>
      <figure
        ref={figure}
        class={mode === 'none' ? 'snap-pic' : 'snap-pic draw'}
        aria-label="The picture"
        style={{
          width: `min(100%, ${area.w}px, calc(70vh * ${area.w / area.h}))`,
          aspectRatio: `${area.w} / ${area.h}`,
        }}
        onPointerDown={(e) => down(e, 'new', { x: 0, y: 0, w: 0, h: 0 })}
        onPointerMove={(e) => drag && setDrag({ ...drag, now: dragged(drag, at(e), area) })}
        onPointerUp={() => {
          if (drag) commit(drag)
          setDrag(undefined)
        }}
        onPointerCancel={() => setDrag(undefined)}
      >
        {url && (
          <img
            src={url}
            alt=""
            draggable={false}
            style={placed({ x: 0, y: 0, w: shot.width, h: shot.height }, area)}
          />
        )}
        {edit.marks.map((m, i) => (
          <button
            key={i}
            type="button"
            class="snap-mark"
            data-mark={i}
            style={placed(shown(i, m.rect), area)}
            disabled={cropping}
            aria-label={`Box ${i + 1}${m.note ? `: ${m.note}` : ''}`}
            aria-describedby={readOnly ? undefined : 'snap-keys'}
            onPointerDown={(e) => down(e, i, m.rect)}
            onKeyDown={(e) => markKey(e, i, m.rect)}
          >
            <b aria-hidden="true">{i + 1}</b>
            {!readOnly && (
              <span class="snap-corner" aria-hidden="true" onPointerDown={(e) => down(e, i, m.rect, true)} />
            )}
          </button>
        ))}
        {drag?.what === 'new' && !cropping && <i class="snap-mark" style={placed(drag.now, area)} />}
        {framed && (
          <button
            type="button"
            class="snap-frame"
            style={placed(framed, area)}
            aria-label="The area to keep"
            aria-describedby="snap-keys"
            ref={(el) => {
              if (el && !el.dataset.seen) el.focus()
              if (el) el.dataset.seen = '1'
            }}
            onPointerDown={(e) => down(e, 'frame', framed)}
            onKeyDown={(e) => frameKey(e, framed)}
          >
            <span
              class="snap-corner"
              aria-hidden="true"
              onPointerDown={(e) => down(e, 'frame', framed, true)}
            />
          </button>
        )}
      </figure>
      {framed && (
        <div class="f">
          <Button small kind="main" onClick={() => apply(framed)}>
            Apply the crop
          </Button>
          <Button small kind="ghost" onClick={() => onMode('none')}>
            Cancel
          </Button>
        </div>
      )}
      {!readOnly && (edit.marks.length > 0 || cropping) && (
        <p id="snap-keys" class="s m">
          Arrows move it. Shift and arrows change its size. Alt makes a step of one pixel.
          {cropping ? ' Enter applies the crop.' : ' Delete removes it.'}
        </p>
      )}
    </>
  )
}
