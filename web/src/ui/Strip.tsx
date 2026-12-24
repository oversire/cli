import { useEffect, useId, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { nextBlock, useKeptFocus } from './roving'
import { STATE_WORDS, StatusGlyph } from './StatusGlyph'
import {
  duration,
  layoutStrip,
  type PlacedBlock,
  STRIP_HEAD,
  STRIP_LANE,
  type StripBlock,
  type StripLane,
  type StripMark,
  type StripRange,
} from './stripLayout'

const MIN_WIDTH = 520 // a narrow page scrolls the strip in its own box

type Props = {
  label: string
  lanes: StripLane[]
  blocks: StripBlock[]
  marks?: StripMark[]
  range: StripRange
  selected?: string | undefined
  onSelect?(id: string): void
  onOpen?(id: string): void
}

// The width of the box. A new render comes each second while time moves.
function useStrip(moves: boolean, live: boolean) {
  const box = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  const [, setSecond] = useState(0)
  useEffect(() => {
    const el = box.current
    if (!el) return
    const sizes = new ResizeObserver(() => setWidth(Math.max(MIN_WIDTH, el.clientWidth)))
    sizes.observe(el)
    return () => sizes.disconnect()
  }, [])
  useEffect(() => {
    if (!moves) return
    const timer = setInterval(() => setSecond((n) => n + 1), 1000)
    return () => clearInterval(timer)
  }, [moves])
  // The now-line is near the end.
  useLayoutEffect(() => {
    if (live && box.current && width) box.current.scrollLeft = box.current.scrollWidth
  }, [live, width])
  return { box, width }
}

// Lanes in time: machines, slots, runs, jobs or workers. The page gives the lanes and the blocks.
export function Strip({ label, lanes, blocks, marks, range, selected, onSelect, onOpen }: Props) {
  const live = range === 'live'
  const { box, width } = useStrip(live || blocks.some((b) => b.end === undefined), live)
  const keep = useKeptFocus<HTMLFieldSetElement>('.sb')
  const [last, setLast] = useState<string>()
  const [tip, setTip] = useState<string>()
  const tipId = useId()
  const now = Date.now()
  const layout = layoutStrip({ lanes, blocks, marks, range, width, now })
  const has = (id: string | undefined) => layout.blocks.some((b) => b.id === id)
  const stop = [last, selected].find(has) ?? layout.blocks[0]?.id
  const shown = layout.blocks.find((b) => b.id === tip)

  const keyDown = (e: KeyboardEvent, b: PlacedBlock) => {
    if (e.altKey || e.ctrlKey || e.metaKey) return
    if (e.key === 'Escape') setTip(undefined)
    else if (e.key === 'Enter') {
      e.preventDefault()
      const enter = onOpen ?? onSelect
      enter?.(b.id)
    } else {
      const to = nextBlock(e.key, layout.blocks, layout.blocks.indexOf(b))
      if (to === undefined) return
      e.preventDefault()
      const all = (e.currentTarget as HTMLElement).closest('.plot')?.querySelectorAll<HTMLElement>('.sb')
      all?.[to]?.focus()
    }
  }
  const lane = (b: PlacedBlock) => lanes[b.row]?.label ?? ''

  return (
    <div class="stripw">
      <div class="lanes" aria-hidden="true" style={{ paddingTop: `${STRIP_HEAD}px` }}>
        {lanes.map((l) => (
          <div key={l.id} class="cut">
            {l.label}
          </div>
        ))}
      </div>
      <div class="strip" ref={box}>
        <fieldset class="plot" style={{ height: `${layout.height}px`, width: `${width}px` }} {...keep}>
          <legend class="sr">{label}</legend>
          {layout.ticks.map((t) => (
            <span key={t.label} aria-hidden="true">
              <span class="tk" style={{ left: `${t.left}px` }}>
                {t.label}
              </span>
              <i class="gl" style={{ left: `${t.left}px` }} />
            </span>
          ))}
          {layout.blocks.map((b) => (
            <span key={b.id}>
              {b.ghost && (
                <i
                  class="gh"
                  style={{ left: `${b.ghost.left}px`, width: `${b.ghost.width}px`, top: `${b.top}px` }}
                />
              )}
              <button
                type="button"
                class={`sb ${b.state} ${b.size}`}
                style={{
                  left: `${b.left}px`,
                  width: `${b.width}px`,
                  top: `${b.top}px`,
                  height: `${STRIP_LANE}px`,
                }}
                data-fid={`strip:${b.id}`}
                tabIndex={b.id === stop ? 0 : -1}
                aria-label={`${b.label}, ${lane(b)}, ${STATE_WORDS[b.state]}`}
                aria-pressed={onSelect ? b.id === selected : undefined}
                aria-describedby={b.id === tip ? tipId : undefined}
                onClick={() => {
                  const click = onSelect ?? onOpen
                  click?.(b.id)
                }}
                onDblClick={() => onOpen?.(b.id)}
                onKeyDown={(e) => keyDown(e, b)}
                onFocus={() => {
                  setLast(b.id)
                  setTip(b.id)
                }}
                onBlur={() => setTip(undefined)}
                onPointerEnter={() => setTip(b.id)}
                onPointerLeave={() => setTip(undefined)}
              >
                {b.size !== 'xs' && (
                  <span class="sbt">
                    <StatusGlyph state={b.state} />
                    {b.size === 'full' && <span class="cut">{b.label}</span>}
                  </span>
                )}
              </button>
            </span>
          ))}
          {layout.marks.map((m) => (
            <span key={m.label} class="mk" style={{ left: `${m.left}px` }}>
              <span class="mkl">{m.label}</span>
            </span>
          ))}
          {layout.now !== undefined && (
            <span class="nowl" style={{ left: `${layout.now}px` }}>
              <span class="nowt">Now</span>
            </span>
          )}
          {shown && (
            <div
              id={tipId}
              role="tooltip"
              class="pop tip"
              style={{
                bottom: `${layout.height - shown.top + 1}px`,
                ...(shown.left > width / 2
                  ? { right: `${width - shown.left - shown.width}px` }
                  : { left: `${shown.left}px` }),
              }}
            >
              <b>{shown.label}</b>{' '}
              <span class="m">
                {lane(shown)} · {STATE_WORDS[shown.state]} · {duration((shown.end ?? now) - shown.start)}
              </span>
            </div>
          )}
        </fieldset>
      </div>
    </div>
  )
}
