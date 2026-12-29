// The Sub-items tab: the sub-items with their states, and a field that adds one.
import { useState } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { RouteProps } from '../../shell/registry'
import { ask } from '../../ui/ask'
import { Bar } from '../../ui/Bar'
import { Button } from '../../ui/Button'
import { Row, Rows } from '../../ui/Rows'
import { TextInput } from '../../ui/TextInput'
import { StateMenu } from '../work-kit/StateMenu'
import { UnsentMark } from '../work-kit/UnsentBoxes'
import { run, useItem } from './data'
import { openSubs, percent } from './model'

export function SubItemsTab({ params }: RouteProps) {
  const read = useItem(params.key ?? '')
  const [title, setTitle] = useState('')
  const [busy, setBusy] = useState(false)
  const item = read.data.value
  if (!item) return null
  const { key, project, url, subItems } = item
  const changed = () => void read.reload()
  const open = openSubs(subItems)
  const done = subItems.length - open

  const add = async () => {
    if (!title.trim() || busy) return
    setBusy(true)
    if (await run('item.create', { project, parent: key, title: title.trim() }, changed)) setTitle('')
    setBusy(false)
  }
  const close = async () => {
    const keys = subItems.filter((s) => !s.done).map((s) => s.key)
    const yes = await ask({ title: 'Close sub-items', body: `Close ${keys.join(', ')}?`, yes: 'Close them' })
    if (yes) await run('item.closeSubItems', { key }, changed)
  }

  return (
    <div class="it-main">
      {!subItems.length && <p class="empty">This item has no sub-item.</p>}
      {subItems.length > 0 && (
        <>
          <div class="f">
            <span class="s m">
              {done} of {subItems.length} done
            </span>
            <span class="grow">
              <Bar
                label={`${done} of ${subItems.length} sub-items done`}
                parts={[{ percent: percent(done, subItems.length), state: 'pass' }]}
              />
            </span>
          </div>
          <Rows label="Sub-items" cols="short">
            {subItems.map((s) => (
              <Row
                key={s.key}
                id={`sub:${s.key}`}
                to={`item/${s.key}`}
                title={s.title}
                k={s.key}
                state={s.done ? 'pass' : 'wait'}
                showActions
                actions={
                  <>
                    {s.unsent && <UnsentMark tracker={s.unsent} />}
                    <StateMenu item={{ ...s, project, url }} changed={changed} />
                  </>
                }
              />
            ))}
          </Rows>
        </>
      )}
      {canWrite.value && (
        <form
          class="f it-wrap"
          onSubmit={(e) => {
            e.preventDefault()
            void add()
          }}
        >
          <TextInput
            aria-label="Title of the new sub-item"
            placeholder="Title of the sub-item"
            value={title}
            onInput={(e) => setTitle(e.currentTarget.value)}
          />
          <Button type="submit" disabled={busy || !title.trim()}>
            Add sub-item
          </Button>
          {open > 0 && (
            <Button kind="ghost" onClick={() => void close()}>
              Close sub-items
            </Button>
          )}
        </form>
      )}
    </div>
  )
}
