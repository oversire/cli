// The map of a project or of one epic: the toolbar, the drawing and the facts of the selection.
import { useMemo, useRef, useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { PlanLink, PlanRelations, ProjectPlan } from '../../api/wire/plan'
import type { EpicView } from '../../api/wire/work'
import { type Command, type RouteProps, useKeys } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Loaded } from '../../ui/Loaded'
import { openMenu } from '../../ui/Menu'
import { Pane } from '../../ui/Pane'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import { Switch } from '../../ui/Switch'
import { TextInput } from '../../ui/TextInput'
import { useQueues } from '../work-kit/queue'
import { useEpic } from '../work-kit/reads'
import { usePlan, write } from './data'
import { drawEpic, epicPlan } from './epicMap'
import { ItemBar } from './ItemBar'
import { isOpen, keyOrder, layout } from './layout'
import { MapCanvas } from './MapCanvas'
import { type MapAct, menuEntries } from './mapMenu'
import { drawMap, type MapDrawing, onlyEpic, PlanModel, startClosed } from './mapModel'
import { runAct } from './mapRuns'
import './plan.css'

function Blocker({ model, item, done }: { model: PlanModel; item: string; done(added: boolean): void }) {
  const others = model.plan.items.filter(
    (i) => isOpen(i) && i.key !== item && !model.blockers(item).includes(i.key),
  )
  const [picked, setPicked] = useState('')
  const [typed, setTyped] = useState('')
  const other = picked || typed.trim().toUpperCase()
  return (
    <Dialog title={`Add a blocker to ${item}`} onClose={() => done(false)}>
      <form
        class="plan-form"
        onSubmit={async (e) => {
          e.preventDefault()
          if (other && (await write('item.relate', { key: item, kind: 'blockedBy', other }, true))) done(true)
        }}
      >
        <Field label="An item of the project">
          <Select
            value={picked}
            onChange={(e) => setPicked(e.currentTarget.value)}
            options={[
              { value: '', label: 'Another key' },
              ...others.map((i) => ({ value: i.key, label: `${i.key} ${i.title}` })),
            ]}
          />
        </Field>
        {!picked && (
          <Field label="Key of any project">
            <TextInput value={typed} onInput={(e) => setTyped(e.currentTarget.value)} />
          </Field>
        )}
        <div class="f end">
          <Button kind="ghost" onClick={() => done(false)}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!other}>
            Add the blocker
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

function Relations({ of }: { of: PlanRelations }) {
  if (of.loaded < of.total)
    return (
      <p class="s m" role="status">
        Links: {of.loaded} of {of.total} items loaded.
      </p>
    )
  if (!of.failed) return null
  return <p class="s m">The links of {of.failed} items did not load.</p>
}

const clamp = (zoom: number, low = 0.4) => Math.max(low, Math.min(1.5, zoom))

function useZoom(selectPath: () => void) {
  const [zoom, setZoom] = useState(1)
  const path = useRef(selectPath)
  path.current = selectPath
  // Fit can go below 40 %. A step out from there does not make the map larger.
  const zoomBy = (by: number) => setZoom((z) => clamp(z + by, Math.min(z, 0.4)))
  const commands = useMemo<Command[]>(
    () => [
      { id: 'plan.zoomIn', title: 'Zoom in the map (also +)', keys: '=', run: () => zoomBy(0.15) },
      { id: 'plan.zoomOut', title: 'Zoom out the map', keys: '-', run: () => zoomBy(-0.15) },
      { id: 'plan.zoomReset', title: 'Zoom the map to 100 %', keys: '0', run: () => setZoom(1) },
      { id: 'plan.selectPath', title: 'Select the critical path', run: () => path.current() },
    ],
    [],
  )
  useKeys(commands)
  // The whole map in its box.
  const fitAll = (width: number, height: number) => {
    const box = document.querySelector('.plan-map')
    if (box) setZoom(clamp(Math.min(box.clientWidth / width, box.clientHeight / height), 0.3))
  }
  return { zoom, zoomBy, fitAll }
}

// The epic of the map, with the keys of its items. A project map has no epic.
type Epic = { id: string; title: string; keys: string[]; done: number; links: PlanLink[] }
type MapProps = { plan: ProjectPlan; epic?: Epic | undefined; query: URLSearchParams; changed(): void }

type ToolsProps = Pick<MapProps, 'plan' | 'epic' | 'query'> &
  Pick<ReturnType<typeof useZoom>, 'zoomBy' | 'fitAll'> & { drawing: MapDrawing }

function MapTools({ plan, epic, query, drawing, zoomBy, fitAll }: ToolsProps) {
  return (
    <div class="tools">
      {epic ? (
        <Switch
          label="Show done"
          count={epic.done}
          checked={query.get('done') !== '0'}
          onChange={(on) => setQuery({ done: on ? undefined : '0' })}
        />
      ) : (
        <>
          <Segmented
            label="View"
            options={[
              { value: 'epics', label: 'Lanes by epic' },
              { value: 'one', label: 'One graph' },
            ]}
            value={query.get('view') === 'one' ? 'one' : 'epics'}
            onChange={(v) => setQuery({ view: v === 'one' ? v : undefined })}
          />
          <Select
            aria-label="Epic"
            value={query.get('epic') ?? ''}
            onChange={(e) => setQuery({ epic: e.currentTarget.value || undefined })}
            options={[
              { value: '', label: 'All epics' },
              ...plan.epics.map((e) => ({ value: e.id, label: e.name })),
            ]}
          />
        </>
      )}
      <TextInput
        type="search"
        aria-label="Find on the map"
        placeholder="Find on the map"
        value={query.get('find') ?? ''}
        onInput={(e) => setQuery({ find: e.currentTarget.value || undefined })}
      />
      {epic ? (
        <span class="s m f map-key">
          <svg width="30" height="8" aria-hidden="true">
            <path class="plan-line" d="M0 4H22" />
            <path d="M21 0 29 4 21 8z" />
          </svg>
          The item at the arrow waits for the other one
        </span>
      ) : (
        <Checkbox
          label="Critical path only"
          checked={query.get('only') === 'critical'}
          onChange={(on) => setQuery({ only: on ? 'critical' : undefined })}
        />
      )}
      <span class="map-zoom">
        <Button small aria-label="Zoom out" onClick={() => zoomBy(-0.15)}>
          −
        </Button>
        <Button small aria-label="Zoom in" onClick={() => zoomBy(0.15)}>
          +
        </Button>
        {/* The axis of the days is above the drawing. */}
        <Button small onClick={() => fitAll(drawing.width, drawing.height + (drawing.days ? 24 : 0))}>
          Fit
        </Button>
      </span>
    </div>
  )
}

// The drawing of the map, the keys that a selection can have, and the item of the bar with no selection: the first
// open item of an epic, or the first item of the critical path.
function useDrawing(model: PlanModel, epic: Epic | undefined, query: URLSearchParams) {
  const full = layout(model.plan, !epic && query.get('view') === 'one' ? 'one' : 'epics')
  const [closed, setClosed] = useState<ReadonlySet<string>>(() =>
    epic ? new Set() : startClosed(model, full),
  )
  const toggleLane = (id: string) => {
    const next = new Set(closed)
    if (!next.delete(id)) next.add(id)
    setClosed(next)
  }
  const showDone = query.get('done') !== '0'
  const open = (k: string) => model.glyph(k) !== 'done'
  const members = (showDone ? epic?.keys : epic?.keys.filter(open)) ?? []
  // The layout of an epic has many passes, so it runs only for new data.
  const own = useMemo(() => epic && drawEpic(members, epic.links), [model.plan, showDone])
  if (own) {
    const first = members.find(open) ?? members[0]
    return { drawing: own, places: new Set(members), first, empty: !members.length, toggleLane }
  }
  const drawing = drawMap(model, onlyEpic(model, full, query.get('epic') ?? ''), closed)
  const first = drawing.nodes.find((n) => n.critical)?.key
  return { drawing, places: new Set(full.places.keys()), first, empty: false, toggleLane }
}

function MapPage({ plan, epic, query, changed }: MapProps) {
  const model = new PlanModel(plan)
  const find = query.get('find') ?? ''
  const only = !epic && query.get('only') === 'critical'
  const { drawing, places, first, empty, toggleLane } = useDrawing(model, epic, query)
  const selection = model.inOrder((query.get('select') ?? '').split(',').filter((k) => places.has(k)))
  const queues = useQueues(plan.project)
  const lane = queues.data.value?.projects[0]?.lane
  const queued = new Set([...(lane?.entries ?? []), ...(lane?.running ?? [])].map((e) => e.key))
  const [blocker, setBlocker] = useState('')
  const select = (keys: string[]) => setQuery({ select: keys.join(',') || undefined })
  const { zoom, zoomBy, fitAll } = useZoom(() =>
    select(drawing.nodes.filter((n) => model.critical(n.key)).map((n) => n.key)),
  )

  const reload = () => {
    changed()
    void queues.reload()
  }
  const run = (act: MapAct, of = selection) =>
    void runAct(act, { model, selection: of, select, blockerFor: setBlocker, changed: reload })
  const facts = { model, selection, queued, write: canWrite.value }

  return (
    <>
      <MapTools plan={plan} epic={epic} query={query} drawing={drawing} zoomBy={zoomBy} fitAll={fitAll} />
      {empty ? (
        <Pane>
          <p class="empty">All items of this epic are done.</p>
        </Pane>
      ) : (
        <Pane class="map">
          <Relations of={plan.relations} />
          <MapCanvas
            model={model}
            drawing={drawing}
            selection={selection}
            find={find}
            criticalOnly={only}
            epic={epic?.title}
            zoom={zoom}
            zoomBy={zoomBy}
            pick={(key, extend) => {
              if (!extend) select([key])
              else select(selection.includes(key) ? selection.filter((k) => k !== key) : [...selection, key])
            }}
            clear={() => select([])}
            open={(key) => run({ do: 'open', key })}
            menu={(key, x, y) => {
              const of = selection.includes(key) ? selection : [key]
              if (of !== selection) select(of)
              openMenu(
                { x, y },
                menuEntries({ ...facts, selection: of }).map((e) => {
                  if (e === 'separator') return e
                  const { act, ...item } = e
                  return { ...item, run: () => run(act, of) }
                }),
              )
            }}
            toggleLane={toggleLane}
          />
          <ItemBar {...facts} run={run} fallback={first} />
        </Pane>
      )}
      {blocker && (
        <Blocker
          model={model}
          item={blocker}
          done={(added) => {
            setBlocker('')
            if (added) reload()
          }}
        />
      )}
    </>
  )
}

export function PlanMap({ params, query }: RouteProps) {
  const project = (params.key ?? '').toUpperCase()
  const plan = usePlan(project)
  return (
    <Loaded of={plan} empty={(p) => (p.items.some(isOpen) ? undefined : 'The project has no open item.')}>
      {(p) => <MapPage key={project} plan={p} query={query} changed={() => void plan.reload()} />}
    </Loaded>
  )
}

type EpicPageProps = { plan: ProjectPlan; epic: EpicView; query: URLSearchParams; changed(): void }

function EpicPage({ plan, epic, query, changed }: EpicPageProps) {
  const full = useMemo(() => epicPlan(plan, epic), [plan, epic])
  const facts: Epic = {
    id: epic.id,
    title: epic.title,
    // By number: a change of a state does not move a node.
    keys: epic.members.map((m) => m.key).sort(keyOrder),
    done: epic.members.filter((m) => m.state === 'done').length,
    links: epic.links ?? [],
  }
  return <MapPage plan={full} epic={facts} query={query} changed={changed} />
}

export function EpicMap({ params, query }: RouteProps) {
  const project = (params.project ?? '').toUpperCase()
  const epic = useEpic(params)
  const plan = usePlan(project)
  return (
    <Loaded of={epic} empty={(e) => (e.members.length ? undefined : 'The epic has no item.')}>
      {(e) => (
        <Loaded of={plan}>
          {(p) => (
            <EpicPage
              key={e.id}
              plan={p}
              epic={e}
              query={query}
              changed={() => void Promise.all([plan.reload(), epic.reload()])}
            />
          )}
        </Loaded>
      )}
    </Loaded>
  )
}
