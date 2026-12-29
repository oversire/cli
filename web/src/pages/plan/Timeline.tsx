// The timeline of a project: one row for each epic and each open item.
import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import type { ProjectPlan } from '../../api/wire/plan'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Facts } from '../../ui/Facts'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { listKeys } from '../../ui/roving'
import { Segmented } from '../../ui/Segmented'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { usePlan } from './data'
import { isOpen } from './layout'
import { count, GLYPHS, PlanModel } from './mapModel'
import {
  type Bar,
  DAY_WIDTH,
  type EpicRow,
  epicSub,
  type ItemRow,
  rowLabel,
  timelineRows,
  type Zoom,
} from './timelineModel'
import './plan.css'

function ItemFacts({ model, row, onClose }: { model: PlanModel; row: ItemRow; onClose(): void }) {
  const { key } = row
  const list = (keys: string[]) => keys.join(', ') || 'Nothing'
  return (
    <Dialog title={model.title(key)} width={440} onClose={onClose}>
      <div class="f s">
        <StatusGlyph state={GLYPHS[model.glyph(key)].state} />
        <span class="k">{key}</span>
        <span class="m">{model.word(key)}</span>
      </div>
      <Facts
        items={[
          { term: 'Forecast', value: model.span(key) },
          { term: 'Slack', value: row.critical ? 'None. It sets the end.' : count(row.slack, 'day') },
          { term: 'Waits for', value: list(model.blockers(key)) },
          { term: 'Unblocks', value: list(model.dependents(key)) },
        ]}
      />
      <div class="f end plan-wrap">
        <Button kind="ghost" onClick={onClose}>
          Close
        </Button>
        <LinkButton to={`item/${key}`}>Open the item</LinkButton>
        <LinkButton kind="main" to={`project/${model.plan.project}/map?select=${key}`}>
          Show on the map
        </LinkButton>
      </div>
    </Dialog>
  )
}

function Track({ bar, today, class: more }: { bar?: Bar | undefined; today: number; class?: string }) {
  return (
    <>
      <i class="plan-tl-today" style={{ left: `calc(var(--day) * ${today})` }} />
      {bar && (
        <i
          class={more}
          style={{ left: `calc(var(--day) * ${bar.from})`, width: `calc(var(--day) * ${bar.length} - 3px)` }}
        />
      )}
    </>
  )
}

function Bars({ plan, zoom }: { plan: ProjectPlan; zoom: Zoom }) {
  const model = new PlanModel(plan)
  const [folded, setFolded] = useState<ReadonlySet<string>>(new Set())
  const [at, setAt] = useState('')
  const [shown, setShown] = useState('')
  const { days, today, ticks, rows } = timelineRows(model, folded)
  const ref = useRef<HTMLDivElement>(null)
  // Today is near the left edge at the start and after a zoom.
  useLayoutEffect(() => {
    if (ref.current) ref.current.scrollLeft = DAY_WIDTH[zoom] * (today - 7)
  }, [zoom, today])

  const ids = rows.map((r) => (r.kind === 'epic' ? `epic:${r.id}` : r.key))
  const stop = ids.includes(at) ? at : ids[0]
  const fold = (row: EpicRow) => {
    const next = new Set(folded)
    if (!next.delete(row.id)) next.add(row.id)
    setFolded(next)
  }
  const row = (r: EpicRow | ItemRow, id: string) => {
    const track = { width: `calc(var(--day) * ${days})` }
    const common = {
      type: 'button' as const,
      'data-fid': `tl:${id}`,
      tabIndex: id === stop ? 0 : -1,
      'aria-label': rowLabel(model, r),
      onFocus: () => setAt(id),
    }
    if (r.kind === 'epic')
      return (
        <button key={id} {...common} class="plan-tl-row epic" aria-expanded={r.open} onClick={() => fold(r)}>
          <span class="plan-tl-label">
            <span class="plan-fold" aria-hidden="true">
              {r.open ? '▾' : '▸'}
            </span>
            <span class="cut">{r.name}</span>
            <span class="s m plan-tl-sub">{epicSub(r)}</span>
          </span>
          <span class="plan-tl-track" style={track}>
            <Track bar={r.bar} today={today} class="plan-tl-span" />
            {r.due && (
              <span class="plan-tl-due s" style={{ left: `calc(var(--day) * ${r.due.day})` }}>
                ◆ {r.due.label}
              </span>
            )}
          </span>
        </button>
      )
    const state = GLYPHS[model.glyph(r.key)].state
    return (
      <button key={id} {...common} class="plan-tl-row" onClick={() => setShown(r.key)}>
        <span class="plan-tl-label">
          <StatusGlyph state={state} />
          <span class="cut">{model.title(r.key)}</span>
        </span>
        <span class="plan-tl-track" style={track}>
          <Track bar={r.bar} today={today} class={`plan-tl-bar ${state}${r.critical ? ' critical' : ''}`} />
          {r.slack > 0 && (
            <i
              class="plan-tl-slack"
              style={{
                left: `calc(var(--day) * ${r.bar.from + r.bar.length})`,
                width: `calc(var(--day) * ${r.slack})`,
              }}
            />
          )}
          <span class="plan-tl-key" style={{ left: `calc(var(--day) * ${r.bar.from} + 6px)` }}>
            {model.short(r.key)}
          </span>
        </span>
      </button>
    )
  }
  const opened = rows.find((r): r is ItemRow => r.kind === 'item' && r.key === shown)
  return (
    <>
      <div ref={ref} class={`plan-tl ${zoom}`} style={{ '--day': `${DAY_WIDTH[zoom]}px` }}>
        <div class="plan-tl-row head" aria-hidden="true">
          <span class="plan-tl-label" />
          <span class="plan-tl-track" style={{ width: `calc(var(--day) * ${days})` }}>
            {ticks.map((t) => (
              <span
                key={t.day}
                class="s m plan-tl-tick"
                style={{ left: `calc(var(--day) * ${t.day} + 3px)` }}
              >
                {t.label}
              </span>
            ))}
          </span>
        </div>
        {/* biome-ignore lint/a11y/useSemanticElements: the rows are buttons, not form fields */}
        <div
          role="group"
          aria-label="Timeline of the open items"
          onKeyDown={(e) =>
            listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('button.plan-tl-row')])
          }
        >
          {rows.map((r, n) => row(r, ids[n] ?? ''))}
        </div>
      </div>
      {opened && <ItemFacts model={model} row={opened} onClose={() => setShown('')} />}
    </>
  )
}

export function Timeline({ params, query }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const plan = usePlan(project)
  const zoom: Zoom = query.get('zoom') === 'weeks' ? 'weeks' : 'days'
  return (
    <>
      <div class="tools">
        <Segmented
          label="Zoom"
          options={[
            { value: 'days', label: 'Days' },
            { value: 'weeks', label: 'Weeks' },
          ]}
          value={zoom}
          onChange={(value) => setQuery({ zoom: value === 'days' ? undefined : value })}
        />
        <span class="s m">
          A thick frame sets the end. A line after a bar is its slack. The line through all rows is today.
        </span>
      </div>
      <Pane>
        <Loaded of={plan} empty={(p) => (p.items.some(isOpen) ? undefined : 'The project has no open item.')}>
          {(p) => <Bars key={project} plan={p} zoom={zoom} />}
        </Loaded>
      </Pane>
    </>
  )
}
