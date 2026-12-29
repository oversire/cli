// The facts of the selection and its buttons, at the bottom of the map.
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { Status } from '../../ui/Status'
import { MAX_TOGETHER, type MapAct, type MenuFacts, ownKeys } from './mapMenu'
import { GLYPHS, linkWords, names } from './mapModel'

type Props = MenuFacts & { run(act: MapAct): void }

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
      <LinkButton kind="main" to={`item/${item}`}>
        Open
      </LinkButton>
      {found && write && !live && found.state !== 'done' && (
        <>
          <Button onClick={() => run({ do: 'plan', key: item })}>Plan</Button>
          <Button onClick={() => run({ do: 'ship', key: item })}>Ship</Button>
        </>
      )}
      {live && <LinkButton to={`item/${item}/session`}>Open session</LinkButton>}
    </div>
  )
}

function One(props: Props & { item: string }) {
  const { model, item } = props
  const found = model.items.get(item)
  const words = linkWords(found?.state === 'done')
  const span = found?.state === 'done' ? '' : model.span(item)
  const note = model.slackNote(item)
  return (
    <>
      <div class="grow">
        <div class="f s">
          <Status state={GLYPHS[model.glyph(item)].state}>{model.word(item)}</Status>
          <span class="k">{item}</span>
        </div>
        <div class="cut plan-bar-title">{model.title(item)}</div>
        {note && <div class="s m">{note}</div>}
      </div>
      {found && (
        <dl class="plan-facts">
          {span && (
            <div>
              <dt>Forecast</dt>
              <dd>{span}</dd>
            </div>
          )}
          <div>
            <dt>{words.up}</dt>
            <dd>{names(model.blockers(item)) || 'Nothing'}</dd>
          </div>
          <div>
            <dt>{words.down}</dt>
            <dd>{names(model.dependents(item)) || 'Nothing'}</dd>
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
