// The drawing of the map: the nodes are buttons and the lines are SVG. One node is a Tab stop.
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { StatusGlyph } from '../../ui/StatusGlyph'
import {
  addDays,
  DAY,
  dateLabel,
  GLYPHS,
  type MapDrawing,
  type MapLine,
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

// The item whose links show: the one below the pointer, else the one selected item.
const focusOf = ({ selection }: CanvasProps, hover: string): string =>
  selection.length > 1 ? '' : hover || (selection[0] ?? '')

// The keys that show at full strength, or undefined for all.
function kept({ model, find }: CanvasProps, one: string): Set<string> | undefined {
  if (find.trim()) {
    const all = [...model.items.keys(), ...model.plan.external.map((e) => e.key)]
    return new Set(all.filter((k) => model.matches(k, find)))
  }
  return one ? new Set(model.chain(one)) : undefined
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
  path,
}: {
  drawing: MapDrawing
  only: boolean
  keep?: Set<string> | undefined
  path?: ((from: string, to: string) => boolean) | undefined // the links of one item
}) {
  const { width, height, days } = drawing
  const epic = !days // the columns of the map of an epic are not days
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
  const on = (l: MapLine) =>
    path
      ? l.to.some((to) => path(l.from, to))
      : !keep || (keep.has(l.from) && l.to.some((to) => keep.has(to)))
  const lines = drawing.lines.map((l) => ({ l, on: on(l), hot: epic && !!path && on(l) }))
  // The lines of the item draw on top.
  lines.sort((a, b) => Number(a.hot) - Number(b.hot))
  return (
    <svg width={width} height={height} aria-hidden="true">
      <defs>
        {marker('plan-critical', 9, 3)}
        {marker('plan-link', epic ? 7 : 6, epic ? 6 : 4)}
        {marker('plan-hot', 7, 6)}
      </defs>
      {Array.from({ length: Math.ceil(days / 2) }, (_, n) => (
        <path key={n} class="plan-grid" d={`M${PAD + n * 2 * DAY - 12} 0V${height}`} />
      ))}
      {lines.map(({ l, on, hot }) => {
        const hide = only && l.kind !== 'critical'
        const end = l.kind === 'critical' ? 'critical' : hot ? 'hot' : 'link'
        return (
          <path
            // Two parts of a long line can have the same ends.
            key={`${l.from} ${l.to.join()} ${l.d}`}
            class={`plan-line ${l.kind}${on ? '' : ' dim'}${hot ? ' hot' : ''}${hide ? ' hide' : ''}`}
            d={l.d}
            marker-end={l.arrow ? `url(#plan-${end})` : undefined}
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
  const all = drawing.nodes.filter((n) => !criticalOnly || n.critical)
  // The Tab stop: the focus, else the selection, else the critical path.
  const has = (k: string | undefined) => !!k && all.some((n) => n.key === k)
  const stop = [focused, selection[0], all.find((n) => n.critical)?.key].find(has) ?? all[0]?.key
  const one = focusOf(props, hover)
  const keep = kept(props, one)
  const path = one && !props.find.trim() ? model.onPath(one) : undefined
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
      model.glyph(n.key) === 'done' && 'done',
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
        stop={n.key === stop}
        on={on}
        told={n.key === told?.key}
      />
    )
  }
  const nodeAt = (e: Event) => (e.target as HTMLElement).closest<HTMLElement>('[data-key]')
  return (
    <>
      {/* biome-ignore lint/a11y/useSemanticElements: a group of the nodes, not form fields */}
      <div
        ref={box}
        class={drawing.days ? 'plan-map' : 'plan-map epic'}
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
          {drawing.days > 0 && (
            <div class="plan-axis s m" aria-hidden="true">
              {Array.from({ length: Math.ceil(drawing.days / 2) }, (_, n) => (
                <span key={n} class={n ? undefined : 'today'} style={{ left: `${PAD + n * 2 * DAY}px` }}>
                  {n ? dateLabel(addDays(model.plan.start, n * 2)) : 'Today'}
                </span>
              ))}
            </div>
          )}
          <div class="plan-canvas" style={{ height: `${drawing.height}px` }}>
            <Lines drawing={drawing} only={criticalOnly} keep={keep} path={path} />
            {drawing.alone && (
              <div class="map-alone" style={{ top: `${drawing.alone.y}px` }}>
                <b>No links</b> <span class="m">{drawing.alone.count}</span>
              </div>
            )}
            {drawing.lanes.map((lane) => (
              <div key={lane.id} class="plan-lane" style={{ top: `${lane.y}px` }}>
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
