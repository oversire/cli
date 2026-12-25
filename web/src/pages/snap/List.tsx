import { errorText } from '../../api/client'
import { canWrite } from '../../api/session'
import type { SnapBasket } from '../../api/wire/snap'
import { navigate } from '../../shell/router'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { IconButton } from '../../ui/IconButton'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { toast } from '../../ui/toast'
import { Add } from './Add'
import { removeBasket, sendBasket, useBaskets } from './api'
import { basketTitle, basketWords } from './model'

export function List() {
  const baskets = useBaskets()
  const open = baskets.data.value?.baskets.filter((b) => b.state === 'open').length
  // The method needs its object.
  const reload = () => baskets.reload()
  return (
    <div class="pg">
      <PageHead
        title="Snap basket"
        answer={open === undefined ? undefined : `${open} open. You can paste a picture on this page.`}
        actions={canWrite.value && <Add onAdded={(a) => navigate(`snap/${a.basket}`)} />}
      />
      <Loaded
        of={baskets}
        empty={(d) => (d.baskets.length ? undefined : 'The basket is empty. Add a picture to start.')}
      >
        {(d) => (
          <>
            <Baskets title="Open" list={d.baskets.filter((b) => b.state === 'open')} reload={reload} />
            <Baskets title="Sent" list={d.baskets.filter((b) => b.state !== 'open')} reload={reload} />
          </>
        )}
      </Loaded>
    </div>
  )
}

type Props = { title: string; list: SnapBasket[]; reload(): Promise<void> }

function Baskets({ title, list, reload }: Props) {
  if (!list.length) return null

  async function run(failed: string, write: () => Promise<unknown>) {
    try {
      await write()
    } catch (err) {
      toast({ title: failed, body: errorText(err), state: 'fail' })
    }
    await reload()
  }

  // A basket that misses files goes to the same place again.
  const retry = (b: SnapBasket) =>
    run('The files did not upload', async () => {
      const r = await sendBasket(b.id, { ...(b.to && { to: b.to }), ...(b.key && { key: b.key }) })
      toast({ title: r.summary, state: r.basket.state === 'sent' ? 'pass' : 'warn' })
    })

  const remove = async (b: SnapBasket) => {
    const body = `${basketTitle(b)}. You cannot undo this.`
    if (!(await ask({ title: 'Remove this basket?', body, yes: 'Remove', risk: true }))) return
    await run('The basket is not removed', () => removeBasket(b.id))
  }

  return (
    <Section title={title} count={list.length}>
      <Rows label={`${title} baskets`}>
        {list.map((b) => (
          <Row
            key={b.id}
            id={`snap:${b.id}`}
            to={`snap/${b.id}`}
            title={basketTitle(b)}
            {...(b.state === 'open' ? {} : { state: b.state === 'sent' ? 'pass' : 'warn' })}
            {...(b.key && { k: b.key })}
            sub={b.missing?.length ? `Not uploaded: ${b.missing.join(', ')}` : basketWords(b)}
            showActions={b.state === 'partial'}
            actions={
              canWrite.value && (
                <>
                  {b.state === 'partial' && (
                    <Button small onClick={() => void retry(b)}>
                      Retry
                    </Button>
                  )}
                  <IconButton
                    small
                    icon="x"
                    label={`Remove ${basketTitle(b)}`}
                    onClick={() => void remove(b)}
                  />
                </>
              )
            }
          />
        ))}
      </Rows>
    </Section>
  )
}
