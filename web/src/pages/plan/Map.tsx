// The map of a project: the toolbar, the drawing and the facts of the selection.
import { useMemo, useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { PlanRelations, ProjectPlan } from '../../api/wire/plan'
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
import { TextInput } from '../../ui/TextInput'
import { usePlan, useQueues, write } from './data'
import { ItemBar } from './ItemBar'
import { isOpen, layout } from './layout'
import { MapCanvas } from './MapCanvas'
import { type MapAct, menuEntries } from './mapMenu'
import { drawMap, onlyEpic, PlanModel, startClosed } from './mapModel'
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

const clamp = (zoom: number) => Math.max(0.4, Math.min(1.5, zoom))

function useZoom() {
  const [zoom, setZoom] = useState(1)
  const zoomBy = (by: number) => setZoom((z) => clamp(z + by))
  const commands = useMemo<Command[]>(
    () => [
      { id: 'plan.zoomIn', title: 'Zoom in the map (also +)', keys: '=', run: () => zoomBy(0.15) },
      { id: 'plan.zoomOut', title: 'Zoom out the map', keys: '-', run: () => zoomBy(-0.15) },
      { id: 'plan.zoomReset', title: 'Zoom the map to 100 %', keys: '0', run: () => setZoom(1) },
    ],
    [],
  )
  useKeys(commands)
  // The whole map in its box.
  const fitAll = (width: number, height: number) => {
    const box = document.querySelector('.plan-map')
    if (box) setZoom(clamp(Math.min(box.clientWidth / width, box.clientHeight / (height + 24))))
  }
  return { zoom, zoomBy, fitAll }
}

function MapPage({ plan, query, changed }: { plan: ProjectPlan; query: URLSearchParams; changed(): void }) {
  const model = new PlanModel(plan)
  const grouping = query.get('view') === 'one' ? 'one' : 'epics'
  const find = query.get('find') ?? ''
  const only = query.get('only') === 'critical'
  const full = layout(plan, grouping)
  const [closed, setClosed] = useState<ReadonlySet<string>>(() => startClosed(model, full))
  const drawing = drawMap(model, onlyEpic(model, full, query.get('epic') ?? ''), closed)
  const selection = model.inOrder((query.get('select') ?? '').split(',').filter((k) => full.places.has(k)))
  const queues = useQueues(plan.project)
  const lane = queues.data.value?.projects[0]?.lane
  const queued = new Set([...(lane?.entries ?? []), ...(lane?.running ?? [])].map((e) => e.key))
  const [blocker, setBlocker] = useState('')
  const { zoom, zoomBy, fitAll } = useZoom()

  const select = (keys: string[]) => setQuery({ select: keys.join(',') || undefined })
  const reload = () => {
    changed()
    void queues.reload()
  }
  const run = (act: MapAct, of = selection) =>
    void runAct(act, { model, selection: of, select, blockerFor: setBlocker, changed: reload })
  const facts = { model, selection, queued, write: canWrite.value }

  return (
    <>
      <div class="tools">
        <Segmented
          label="View"
          options={[
            { value: 'epics', label: 'Lanes by epic' },
            { value: 'one', label: 'One graph' },
          ]}
          value={grouping}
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
        <TextInput
          type="search"
          aria-label="Find on the map"
          placeholder="Find on the map"
          value={find}
          onInput={(e) => setQuery({ find: e.currentTarget.value || undefined })}
        />
        <Checkbox
          label="Critical path only"
          checked={only}
          onChange={(on) => setQuery({ only: on ? 'critical' : undefined })}
        />
        <Button onClick={() => select(drawing.nodes.filter((n) => n.critical).map((n) => n.key))}>
          Select the path
        </Button>
        <span class="grow" />
        <Button small aria-label="Zoom out" onClick={() => zoomBy(-0.15)}>
          −
        </Button>
        <Button small aria-label="Zoom in" onClick={() => zoomBy(0.15)}>
          +
        </Button>
        <Button small onClick={() => fitAll(drawing.width, drawing.height)}>
          Fit
        </Button>
      </div>
      <Pane class="map">
        <Relations of={plan.relations} />
        <MapCanvas
          model={model}
          drawing={drawing}
          selection={selection}
          find={find}
          criticalOnly={only}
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
          toggleLane={(id) => {
            const next = new Set(closed)
            if (!next.delete(id)) next.add(id)
            setClosed(next)
          }}
        />
        <ItemBar {...facts} run={run} fallback={drawing.nodes.find((n) => n.critical)?.key} />
      </Pane>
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
