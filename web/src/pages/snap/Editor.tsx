import { useEffect, useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { SnapBasket, SnapShot, SnapShotEdit } from '../../api/wire/snap'
import type { RouteProps } from '../../shell/registry'
import { useKeys } from '../../shell/registry'
import { navigate, setQuery } from '../../shell/router'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { Add } from './Add'
import { removeBasket, useBasket, usePicture } from './api'
import { useDraft } from './draft'
import { areaOf, basketTitle, change, Edit, editOf, middle, reorder, shotsText } from './model'
import { type Mode, Picture } from './Picture'
import { deliver, Send, Take } from './Send'

export function Editor({ params, query }: RouteProps) {
  const basket = useBasket(params.id ?? '')
  const data = basket.data.value
  // The method needs its object.
  const reload = () => basket.reload()
  return (
    <div class="pg">
      <PageHead
        title="Snap basket"
        crumb={[{ to: 'snap', label: 'All baskets' }]}
        answer={data && basketTitle(data)}
      />
      <Loaded of={basket}>
        {(b) =>
          b.state === 'open' && canWrite.value ? (
            <Open key={b.id} basket={b} reload={reload} query={query} />
          ) : (
            <Closed key={b.id} basket={b} reload={reload} query={query} />
          )
        }
      </Loaded>
    </div>
  )
}

type Props = { basket: SnapBasket; reload(): Promise<void>; query: URLSearchParams }

const picked = (basket: SnapBasket, shots: SnapShotEdit[], query: URLSearchParams) => {
  const id = shots.find((e) => e.id === query.get('shot'))?.id ?? shots[0]?.id
  const shot = basket.shots.find((s) => s.id === id)
  const edit = shots.find((e) => e.id === id)
  return shot && edit ? { shot, edit } : undefined
}

// The buttons that pick a screenshot, when the basket has more than one.
function Shots({ shots, at }: { shots: SnapShotEdit[]; at: string }) {
  if (shots.length < 2) return null
  return (
    <fieldset class="chips">
      <legend class="sr">Screenshot</legend>
      {shots.map((e, i) => (
        <button
          key={e.id}
          type="button"
          class="chip"
          aria-pressed={e.id === at}
          onClick={() => setQuery({ shot: e.id })}
        >
          Screenshot {i + 1}
        </button>
      ))}
    </fieldset>
  )
}

const focusOn = (selector: string) =>
  requestAnimationFrame(() => document.querySelector<HTMLElement>(selector)?.focus())

async function drop(basket: SnapBasket) {
  const body = `${basketTitle(basket)}. You cannot undo this.`
  if (!(await ask({ title: 'Remove this basket?', body, yes: 'Remove', risk: true }))) return
  await removeBasket(basket.id)
  navigate('snap', { replace: true })
}

function Open({ basket, reload, query }: Props) {
  const draft = useDraft(basket, reload)
  const shots = draft.history.now
  const current = picked(basket, shots, query)
  const [mode, setMode] = useState<Mode>('none')
  const picture = usePicture(basket.id, current?.shot.id ?? '')
  useEffect(() => setMode('none'), [current?.shot.id])
  useShortcuts(draft, (next) => setMode(mode === next ? 'none' : next))

  if (!current) return <p class="empty">Loading</p>
  const { shot, edit } = current
  const set = (next: SnapShotEdit, tag?: string) =>
    draft.change(
      change(shots, edit.id, () => next),
      tag,
    )

  // A keyboard click has no pointer to drag, so it makes a box to move.
  function box(e: MouseEvent) {
    if (e.detail > 0) return setMode(mode === 'box' ? 'none' : 'box')
    set(Edit.add(edit, middle(areaOf(shot, edit.crop))))
    focusOn(`[data-mark="${edit.marks.length}"]`)
  }

  async function remove() {
    const body = 'The picture and its boxes go away. You cannot undo this.'
    if (!(await ask({ title: 'Remove this screenshot?', body, yes: 'Remove', risk: true }))) return
    draft.cut(shots.filter((x) => x.id !== edit.id))
  }

  const at = shots.findIndex((x) => x.id === edit.id)
  return (
    <div class="snap-cols">
      <div class="snap-main">
        <Shots shots={shots} at={edit.id} />
        <div class="f snap-tools">
          <Button small aria-pressed={mode === 'box'} data-tool="box" onClick={box}>
            Draw a box
          </Button>
          <Button
            small
            aria-pressed={mode === 'crop'}
            onClick={() => setMode(mode === 'crop' ? 'none' : 'crop')}
          >
            Crop
          </Button>
          {edit.crop && (
            <Button small kind="ghost" onClick={() => set(Edit.crop(edit, shot, undefined))}>
              Show all of it
            </Button>
          )}
          <Button small kind="ghost" disabled={!draft.history.canUndo} onClick={draft.undo}>
            Undo
          </Button>
          <Button small kind="ghost" disabled={!draft.history.canRedo} onClick={draft.redo}>
            Redo
          </Button>
          <span class="grow" />
          <span class="s m">{draft.dirty ? 'Not saved yet' : 'Saved'}</span>
        </div>
        {draft.error && (
          <div class="note" role="alert">
            <Status state="fail">Not saved</Status>
            <span class="grow">{draft.error}</span>
            <Button small onClick={() => void draft.flush()}>
              Retry
            </Button>
          </div>
        )}
        {picture.error && (
          <p class="note" role="alert">
            {picture.error}
          </p>
        )}
        <Picture
          shot={shot}
          edit={edit}
          url={picture.url}
          mode={mode}
          onMode={setMode}
          onEdit={set}
          onDropped={() => focusOn('[data-tool="box"]')}
        />
        <Field label="What is wrong here?">
          <TextArea
            value={edit.note ?? ''}
            onInput={(e) => set(Edit.note(edit, e.currentTarget.value), `note:${edit.id}`)}
          />
        </Field>
        <Notes edit={edit} set={set} />
        <div class="f snap-tools">
          {shots.length > 1 && (
            <>
              <Button
                small
                kind="ghost"
                disabled={at === 0}
                onClick={() => draft.change(reorder(shots, edit.id, -1))}
              >
                Move earlier
              </Button>
              <Button
                small
                kind="ghost"
                disabled={at === shots.length - 1}
                onClick={() => draft.change(reorder(shots, edit.id, 1))}
              >
                Move later
              </Button>
            </>
          )}
          <Button small kind="ghost" onClick={() => void remove()}>
            Remove the screenshot
          </Button>
          <Button small kind="ghost" onClick={() => void drop(basket)}>
            Remove the basket
          </Button>
        </div>
      </div>
      <aside class="snap-side">
        <Add basket={basket.id} onAdded={(a) => void reload().then(() => setQuery({ shot: a.shot }))} />
        <Send
          basket={basket}
          project={draft.project}
          onProject={draft.setProject}
          flush={draft.flush}
          reload={reload}
          query={query}
        />
      </aside>
    </div>
  )
}

function useShortcuts(draft: ReturnType<typeof useDraft>, tool: (mode: Mode) => void) {
  const [now] = useState(() => ({ draft, tool }))
  Object.assign(now, { draft, tool })
  const [commands] = useState(() => [
    { id: 'snap.undo', title: 'Undo the last change', keys: 'z', run: () => now.draft.undo() },
    { id: 'snap.redo', title: 'Redo', keys: 'Shift+z', run: () => now.draft.redo() },
    { id: 'snap.box', title: 'Draw a box', keys: 'b', run: () => now.tool('box') },
    { id: 'snap.crop', title: 'Crop the picture', keys: 'c', run: () => now.tool('crop') },
  ])
  useKeys(commands)
}

function Notes({ edit, set }: { edit: SnapShotEdit; set(next: SnapShotEdit, tag?: string): void }) {
  return (
    <>
      {edit.marks.map((m, i) => (
        <div class="snap-note" key={i}>
          <Field label={`Note of box ${i + 1}`}>
            <TextInput
              value={m.note ?? ''}
              onInput={(e) => set(Edit.label(edit, i, e.currentTarget.value), `label:${edit.id}:${i}`)}
            />
          </Field>
          <IconButton small icon="x" label={`Remove box ${i + 1}`} onClick={() => set(Edit.drop(edit, i))} />
        </div>
      ))}
    </>
  )
}

// One screenshot of a basket that the user cannot change.
function Shown({ basket, shot, n }: { basket: string; shot: SnapShot; n: number }) {
  const picture = usePicture(basket, shot.id)
  const edit = editOf(shot)
  return (
    <section class="snap-main" aria-label={`Screenshot ${n}`}>
      <Picture
        shot={shot}
        edit={edit}
        url={picture.url}
        mode="none"
        onMode={() => undefined}
        onEdit={() => undefined}
        onDropped={() => undefined}
        readOnly
      />
      {shot.note && <p class="snap-text">{shot.note}</p>}
      {shot.marks.some((m) => m.note) && (
        <ol class="snap-text">
          {shot.marks.map((m, i) => (
            <li key={i}>{m.note}</li>
          ))}
        </ol>
      )}
    </section>
  )
}

function Fate({ basket, reload }: { basket: SnapBasket; reload(): Promise<void> }) {
  if (basket.state === 'open') return null
  const { key, to } = basket
  const retry = async () => {
    if (await deliver(basket.id, { ...(to && { to }), ...(key && { key }) })) await reload()
  }
  return (
    <div class="note">
      {basket.state === 'partial' ? (
        <Status state="warn">Not all uploaded</Status>
      ) : (
        <Status state="pass">Sent</Status>
      )}
      <span class="grow">
        {basket.missing?.length ? `Missing: ${basket.missing.join(', ')}. ` : ''}
        {key ? <Link to={`item/${key}`}>{key}</Link> : basket.session && `Session ${basket.session}`}
      </span>
      {basket.state === 'partial' && canWrite.value && (
        <Button small onClick={() => void retry()}>
          Retry
        </Button>
      )}
    </div>
  )
}

function Closed({ basket, reload }: Props) {
  return (
    <div class="snap-done">
      <Fate basket={basket} reload={reload} />
      {basket.shots.map((s, i) => (
        <Shown key={s.id} basket={basket.id} shot={s} n={i + 1} />
      ))}
      <p class="s m">{shotsText(basket.shots.length)}</p>
      <div class="f snap-tools">
        <Take basket={basket} />
        {canWrite.value && (
          <Button small kind="ghost" onClick={() => void drop(basket)}>
            Remove the basket
          </Button>
        )}
      </div>
    </div>
  )
}
