// The drawing of the map: the nodes are buttons and the lines are SVG. One node is a Tab stop, and one of the
// done items.
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { StatusGlyph } from '../../ui/StatusGlyph'
import {
  addDays,
  DAY,
  dateLabel,
  GLYPHS,
  type MapDrawing,
  type MapNode,
  PAD,
  type PlanModel,
} from './mapModel'
import { NodeTip, TIP_ID } from './NodeTip'

export type CanvasProps = {
  model: PlanModel
  drawing: MapDrawing
  selection: string[]
  find: string
  criticalOnly: boolean
  zoom: number
  epic?: string | undefined // the title of the epic of the map
  pick(key: string, extend: boolean): void
  clear(): void
  open(key: string): void
  menu(key: string, x: number, y: number): void
  zoomBy(by: number): void
  toggleLane(id: string): void
}

const ARROWS = { ArrowLeft: 'left', ArrowRight: 'right', ArrowUp: 'up', ArrowDown: 'down' } as const

// The keys that show at full strength, or undefined for all.
function kept({ model, selection, find }: CanvasProps, hover: string): Set<string> | undefined {
  if (find.trim()) {
    const all = [...model.items.keys(), ...model.plan.external.map((e) => e.key)]
    return new Set(all.filter((k) => model.matches(k, find)))
  }
  const one = hover || (selection.length === 1 ? selection[0] : '')
  // A done item has no links to show.
  return one && selection.length < 2 && model.glyph(one) !== 'done' ? new Set(model.chain(one)) : undefined
}

// The selected node stays at its place on the screen when a live update moves it.
function useKeptPlace(box: { current: HTMLDivElement | null }, node: MapNode | undefined, zoom: number) {
  const last = useRef<MapNode | undefined>(undefined)
  useLayoutEffect(() => {
    const was = last.current
    last.current = node
    const el = box.current
    if (!el || !node) return
    if (!was)
      el.querySelector(`[data-key="${node.key}"]`)?.scrollIntoView({ block: 'center', inline: 'center' })
    else if (was.key === node.key) {
      el.scrollLeft += (node.x - was.x) * zoom
      el.scrollTop += (node.y - was.y) * zoom
    }
  }, [node?.key, node?.x, node?.y])
}

function Node({
  n,
  model,
  ...p
}: {
  n: MapNode
  model: PlanModel
  class: string
  stop: boolean
  on: boolean
  told: boolean // the tooltip describes it
}) {
  const glyph = <StatusGlyph state={GLYPHS[model.glyph(n.key)].state} />
  return (
    <button
      type="button"
      class={p.class}
      data-key={n.key}
      data-fid={`map:${n.key}`}
      tabIndex={p.stop ? 0 : -1}
      aria-label={model.spoken(n.key)}
      aria-pressed={p.on}
      aria-describedby={p.told ? TIP_ID : undefined}
      style={{ left: `${n.x}px`, top: `${n.y}px`, width: `${n.w}px` }}
    >
      {n.critical ? (
        <>
          <span class="kk">
            {glyph}
            {n.key}
          </span>
          <span class="tt">{model.title(n.key)}</span>
        </>
      ) : (
        <>
          {glyph}
          <span class="cut">{model.short(n.key)}</span>
        </>
      )}
    </button>
  )
}

function Lines({
  drawing,
  only,
  keep,
}: {
  drawing: MapDrawing
  only: boolean
  keep?: Set<string> | undefined
}) {
  const { width, height, days, today } = drawing
  const marker = (id: string, size: number, ref: number) => (
    <marker
      id={id}
      viewBox="0 0 8 8"
      refX={ref}
      refY="4"
      markerWidth={size}
      markerHeight={size}
      markerUnits="userSpaceOnUse"
      orient="auto"
    >
      <path d="M0 0 8 4 0 8z" />
    </marker>
  )
  return (
    <svg width={width} height={height} aria-hidden="true">
      <defs>
        {marker('plan-critical', 9, 3)}
        {marker('plan-link', 6, 4)}
      </defs>
      {Array.from({ length: Math.ceil(days / 2) }, (_, n) => (
        <path key={n} class="plan-grid" d={`M${today + n * 2 * DAY - 12} 0V${height}`} />
      ))}
      {drawing.lines.map((l) => {
        const hide = only && l.kind !== 'critical'
        const dim = keep && !(keep.has(l.from) && keep.has(l.to))
        return (
          <path
            key={`${l.from} ${l.to}`}
            class={`plan-line ${l.kind}${dim ? ' dim' : ''}${hide ? ' hide' : ''}`}
            d={l.d}
            marker-end={`url(#plan-${l.kind === 'critical' ? 'critical' : 'link'})`}
          />
        )
      })}
    </svg>
  )
}

type Tip = { key: string; anchor: HTMLElement }

// The tooltip shows after a delay. A scroll of the page or of the map hides it.
function useTip() {
  const [tip, setTip] = useState<Tip>()
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  const hide = () => {
    clearTimeout(timer.current)
    setTip(undefined)
  }
  const show = (anchor: HTMLElement | null, wait: number) => {
    hide()
    const key = anchor?.dataset.key
    if (anchor && key) timer.current = setTimeout(() => setTip({ key, anchor }), wait)
  }
  useEffect(() => () => clearTimeout(timer.current), [])
  useEffect(() => {
    if (!tip) return
    // The timer of a next node stays: the focus of a key scrolls the map to it.
    const scroll = () => setTip(undefined)
    addEventListener('scroll', scroll, true)
    return () => removeEventListener('scroll', scroll, true)
  }, [tip])
  return { tip, show, hide }
}

const keyOf = (e: Event) => (e.target as HTMLElement).closest<HTMLElement>('[data-key]')?.dataset.key

export function MapCanvas(props: CanvasProps) {
  const { model, drawing, selection, criticalOnly, zoom } = props
  const box = useRef<HTMLDivElement>(null)
  const [focused, setFocused] = useState('')
  const [hover, setHover] = useState('')
  const nodes = drawing.nodes.filter((n) => !criticalOnly || n.critical)
  const done = criticalOnly ? [] : drawing.done
  const all = [...done, ...nodes]
  // The Tab stop of a group of nodes: the focus, else the selection, else the critical path.
  const stopOf = (group: MapNode[]) => {
    const has = (k: string | undefined) => !!k && group.some((n) => n.key === k)
    return [focused, selection[0], group.find((n) => n.critical)?.key].find(has) ?? group[0]?.key
  }
  const stops = [stopOf(nodes), stopOf(done)]
  const keep = kept(props, hover)
  const { tip, show, hide } = useTip()
  const told = tip && all.some((n) => n.key === tip.key) ? tip : undefined
  useKeptPlace(
    box,
    all.find((n) => n.key === selection[0]),
    zoom,
  )

  // The wheel listener is not passive, so it can stop the zoom of the browser.
  const zoomBy = useRef(props.zoomBy)
  zoomBy.current = props.zoomBy
  useEffect(() => {
    const el = box.current
    const wheel = (e: WheelEvent) => {
      if (!e.ctrlKey && !e.metaKey) return
      e.preventDefault()
      zoomBy.current(-e.deltaY * 0.004)
    }
    el?.addEventListener('wheel', wheel, { passive: false })
    return () => el?.removeEventListener('wheel', wheel)
  }, [])

  // An arrow moves the focus along a link or in the day column. With one item selected, the selection goes too.
  const arrow = (key: string, dir: 'left' | 'right' | 'up' | 'down') => {
    const to = model.next(all, key, dir)
    if (!to) return
    if (selection.length < 2) props.pick(to, false)
    box.current?.querySelector<HTMLElement>(`[data-key="${to}"]`)?.focus()
  }
  // The keys of a node. False: the key is not one of them.
  const nodeKey = (e: KeyboardEvent, key: string): boolean => {
    const dir = ARROWS[e.key as keyof typeof ARROWS]
    if (dir) arrow(key, dir)
    else if (e.key === 'Enter') props.open(key)
    else if (e.key === ' ') props.pick(key, true)
    else if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
      const at = (e.target as HTMLElement).getBoundingClientRect()
      props.menu(key, at.left, at.bottom)
    } else return false
    return true
  }
  const onKeyDown = (e: KeyboardEvent) => {
    if (e.ctrlKey || e.metaKey || e.altKey) return
    const key = keyOf(e)
    if (e.key === '+') props.zoomBy(0.15)
    // Esc closes the tooltip first.
    else if (e.key === 'Escape') told ? hide() : props.clear()
    else if (key && nodeKey(e, key)) e.preventDefault()
  }

  // A drag on the ground moves the map. A finger scrolls it without this.
  const drag = (e: PointerEvent) => {
    const el = box.current
    if (!el || e.button || e.pointerType === 'touch' || (e.target as Element).closest('button')) return
    const [x, y] = [e.clientX + el.scrollLeft, e.clientY + el.scrollTop]
    const move = (m: PointerEvent) => {
      el.scrollLeft = x - m.clientX
      el.scrollTop = y - m.clientY
    }
    const up = () => {
      removeEventListener('pointermove', move)
      removeEventListener('pointerup', up)
    }
    addEventListener('pointermove', move)
    addEventListener('pointerup', up)
  }

  const node = (n: MapNode) => {
    const on = selection.includes(n.key)
    const look = [
      'plan-nd',
      n.critical && 'cr',
      n.outside && 'ext',
      n.lane === 'done' && 'done',
      model.items.get(n.key)?.noSpec && 'nospec',
      on && 'on',
      keep && !keep.has(n.key) && 'dim',
      criticalOnly && !n.critical && 'hide',
    ]
    return (
      <Node
        key={n.key}
        n={n}
        model={model}
        class={look.filter(Boolean).join(' ')}
        stop={stops.includes(n.key)}
        on={on}
        told={n.key === told?.key}
      />
    )
  }
  const nodeAt = (e: Event) => (e.target as HTMLElement).closest<HTMLElement>('[data-key]')
  // The x of the block of the done items ends at the lanes of the open ones.
  const lanesAt = drawing.today - PAD

  return (
    <>
      {/* biome-ignore lint/a11y/useSemanticElements: a group of the nodes, not form fields */}
      <div
        ref={box}
        class="plan-map"
        role="group"
        aria-label="Map of the items. The arrow keys follow the links. Shift and click selects more items."
        onKeyDown={onKeyDown}
        // Firefox clicks a button on the release of Space.
        onKeyUp={(e) => e.key === ' ' && keyOf(e) && e.preventDefault()}
        onPointerDown={(e) => {
          hide()
          drag(e)
        }}
        onPointerOver={(e) => {
          const key = keyOf(e) ?? ''
          setHover(key)
          if (key !== hover && e.pointerType !== 'touch') show(nodeAt(e), 300)
        }}
        onPointerLeave={() => {
          setHover('')
          hide()
        }}
        onFocusCapture={(e) => {
          setFocused((f) => keyOf(e) ?? f)
          // The wait lets the scroll of the focus end first.
          if ((e.target as Element).matches(':focus-visible')) show(nodeAt(e), 80)
        }}
        onBlurCapture={hide}
        onClick={(e) => {
          const key = keyOf(e)
          if (key) props.pick(key, e.shiftKey || e.metaKey || e.ctrlKey)
        }}
        onDblClick={(e) => {
          const key = keyOf(e)
          if (key) props.open(key)
        }}
        onContextMenu={(e) => {
          const key = keyOf(e)
          if (!key) return
          e.preventDefault()
          hide()
          props.menu(key, e.clientX, e.clientY)
        }}
      >
        <div style={{ zoom, width: `${drawing.width}px` }}>
          <div class="plan-axis s m" aria-hidden="true">
            {drawing.done.length > 0 && <span style={{ left: `${PAD}px` }}>Done</span>}
            {Array.from({ length: Math.ceil(drawing.days / 2) }, (_, n) => (
              <span
                key={n}
                class={n ? undefined : 'today'}
                style={{ left: `${drawing.today + n * 2 * DAY}px` }}
              >
                {n ? dateLabel(addDays(model.plan.start, n * 2)) : 'Today'}
              </span>
            ))}
          </div>
          <div class="plan-canvas" style={{ height: `${drawing.height}px` }}>
            {drawing.done.length > 0 && <div class="plan-done" style={{ width: `${lanesAt - 6}px` }} />}
            <Lines drawing={drawing} only={criticalOnly} keep={keep} />
            {drawing.done.map(node)}
            {drawing.lanes.map((lane) => (
              <div
                key={lane.id}
                class="plan-lane"
                style={{ top: `${lane.y}px`, left: drawing.done.length ? `${lanesAt}px` : 0 }}
              >
                <div class="f">
                  <button
                    type="button"
                    class="plan-lane-name"
                    aria-expanded={lane.open}
                    onClick={() => props.toggleLane(lane.id)}
                  >
                    <span aria-hidden="true">{lane.open ? '▾' : '▸'}</span>
                    {lane.name}
                  </button>
                  <span class="s m">{[lane.count, lane.note].filter(Boolean).join(', ')}</span>
                </div>
              </div>
            ))}
            {drawing.ticks.map((t) => (
              <i
                key={t.key}
                class={t.runs ? 'plan-tick run' : 'plan-tick'}
                style={{ left: `${t.x}px`, top: `${t.y}px` }}
              />
            ))}
            {drawing.nodes.map(node)}
          </div>
        </div>
      </div>
      {told && <NodeTip model={model} node={told.key} anchor={told.anchor} epic={props.epic} />}
    </>
  )
}
