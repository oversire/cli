// The facts of the selection and its buttons, at the bottom of the map.
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { MAX_TOGETHER, type MapAct, type MenuFacts, ownKeys } from './mapMenu'
import { GLYPHS, type PlanModel } from './mapModel'

type Props = MenuFacts & { run(act: MapAct): void }

const list = (model: PlanModel, keys: string[]) => {
  if (!keys.length) return 'Nothing'
  const names = keys.slice(0, 2).map((k) => model.short(k))
  return `${names.join(', ')}${keys.length > 2 ? ` and ${keys.length - 2} more` : ''}`
}

function Many({ model, selection, write, queued, run }: Props) {
  const { own, note } = ownKeys(model, selection)
  const fresh = own.filter((k) => !queued.has(k))
  const n = own.length
  return (
    <>
      <div class="grow" role="status">
        <b>{selection.length} items selected</b>
        <div class="s m">One session plans them in the order of the map.{note}</div>
      </div>
      <div class="f plan-wrap">
        <Button kind="ghost" onClick={() => run({ do: 'clear' })}>
          Clear
        </Button>
        {write && (
          <>
            <Button disabled={!fresh.length} onClick={() => run({ do: 'queue', keys: fresh })}>
              Add to queue
            </Button>
            <Button disabled={!n} onClick={() => run({ do: 'shipInOrder', keys: own })}>
              Ship {n} in map order
            </Button>
            <Button
              kind="main"
              disabled={n < 2 || n > MAX_TOGETHER}
              onClick={() => run({ do: 'planTogether', keys: own })}
            >
              Plan {n} together
            </Button>
          </>
        )}
      </div>
    </>
  )
}

function Buttons({ model, write, run, item }: Props & { item: string }) {
  const found = model.items.get(item)
  const live = found?.state === 'working' || found?.state === 'input'
  return (
    <div class="f plan-wrap">
      {!found && <LinkButton to={`item/${item}`}>Open</LinkButton>}
      {found && write && !live && (
        <>
          <Button onClick={() => run({ do: 'plan', key: item })}>Plan</Button>
          <Button kind="main" onClick={() => run({ do: 'ship', key: item })}>
            Ship
          </Button>
        </>
      )}
      {live && (
        <LinkButton kind="main" to={`item/${item}/session`}>
          Open session
        </LinkButton>
      )}
    </div>
  )
}

function One(props: Props & { item: string }) {
  const { model, item } = props
  const found = model.items.get(item)
  return (
    <>
      <div class="grow">
        <div class="f s">
          <StatusGlyph state={GLYPHS[model.glyph(item)].state} />
          <span class="k">{item}</span>
          <span class="m">{model.word(item)}</span>
        </div>
        <div class="cut plan-bar-title">{model.title(item)}</div>
        <div class="s m">{model.slackNote(item)}</div>
      </div>
      {found && (
        <dl class="plan-facts">
          <div>
            <dt>Forecast</dt>
            <dd>{model.span(item) || 'Done'}</dd>
          </div>
          <div>
            <dt>Waits for</dt>
            <dd>{list(model, model.blockers(item))}</dd>
          </div>
          <div>
            <dt>Unblocks</dt>
            <dd>{list(model, model.dependents(item))}</dd>
          </div>
        </dl>
      )}
      <Buttons {...props} />
    </>
  )
}

// With no selection, the bar shows the first item of the critical path.
export function ItemBar(props: Props & { fallback: string | undefined }) {
  const item = props.selection[0] ?? props.fallback
  return (
    <section class="plan-bar" aria-label="Selection">
      {props.selection.length > 1 ? <Many {...props} /> : item && <One {...props} item={item} />}
    </section>
  )
}
