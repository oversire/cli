// What each account costs. A Mac login is an account too.
import { useState } from 'preact/hooks'
import { send } from '../../../api/client'
import type { Resource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { AccountPriceView, PricesPage } from '../../../api/wire/prices'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { TextInput } from '../../../ui/TextInput'
import { useGet, write } from './api'
import { options, type PricingDraft, pricingBody, pricingDraft, usd } from './model'
import { FormError, Item, List } from './parts'

const price = ({ pricing }: AccountPriceView) => {
  if (pricing.kind === 'none') return 'No price'
  if (pricing.kind === 'card') {
    const discount = pricing.discountPct ? `, ${pricing.discountPct}% off` : ''
    return `Rate card ${pricing.card ?? 'of the models'}${discount}`
  }
  const period = pricing.period === 'yearly' ? 'each year' : 'each month'
  return `Subscription, ${usd(pricing.fee ?? 0)} ${period}`
}

export function AccountPrices() {
  const prices = useGet<PricesPage>('/v1/prices')
  const [editing, setEditing] = useState<AccountPriceView>()
  return (
    <Section title="Prices of the accounts">
      <Loaded
        of={prices}
        empty={(d) => (d.accounts.length ? undefined : 'No account has a price or a session yet.')}
      >
        {({ accounts }) => (
          <List label="Prices of the accounts">
            {accounts.map((a) => (
              <Item
                key={a.account}
                title={<b>{a.label ?? a.account}</b>}
                sub={[
                  price(a),
                  a.macLogin ? 'login of a machine' : '',
                  a.referenceUsd ? `${usd(a.referenceUsd)} at list price in this period` : '',
                ]
                  .filter(Boolean)
                  .join(' · ')}
              >
                <Button
                  small
                  disabled={!canWrite.value}
                  aria-label={`Change the price of ${a.label ?? a.account}`}
                  onClick={() => setEditing(a)}
                >
                  Price
                </Button>
              </Item>
            ))}
          </List>
        )}
      </Loaded>
      {editing && <PriceForm of={editing} prices={prices} onClose={() => setEditing(undefined)} />}
    </Section>
  )
}

type FormProps = { of: AccountPriceView; prices: Resource<PricesPage>; onClose(): void }

function PriceForm({ of, prices, onClose }: FormProps) {
  const [d, setDraft] = useState(() => pricingDraft(of.pricing))
  const [error, setError] = useState<string>()
  const set = (part: Partial<PricingDraft>) => setDraft((old) => ({ ...old, ...part }))
  const cards = (none: string, current: string) =>
    options(
      [
        { value: '', label: none },
        ...(prices.data.value?.cards ?? []).map((c) => ({ value: c.card.id, label: c.card.name })),
      ],
      current,
    )
  const save = async () => {
    const failed = await write(
      'Saved the price',
      async () =>
        send('PUT', `/v1/agent-accounts/${encodeURIComponent(of.account)}/price`, pricingBody(of.account, d)),
      prices,
    )
    if (failed) setError(failed)
    else onClose()
  }
  const number = (key: 'fee' | 'renewDay' | 'renewMonth' | 'discount', label: string) => (
    <Field label={label}>
      <TextInput value={d[key]} inputMode="decimal" onInput={(e) => set({ [key]: e.currentTarget.value })} />
    </Field>
  )
  return (
    <Dialog title={`Price of ${of.label ?? of.account}`} onClose={onClose}>
      <form
        class="ag-form"
        onSubmit={(e) => {
          e.preventDefault()
          void save()
        }}
      >
        <Field label="Kind">
          <Select
            value={d.kind}
            options={[
              { value: 'subscription', label: 'Subscription' },
              { value: 'card', label: 'Pay for each token' },
              { value: 'none', label: 'No price' },
            ]}
            onChange={(e) => set({ kind: e.currentTarget.value as PricingDraft['kind'] })}
          />
        </Field>
        {d.kind === 'subscription' && (
          <>
            {number('fee', 'Fee in dollars')}
            <Field label="Period">
              <Select
                value={d.period}
                options={[
                  { value: 'monthly', label: 'Monthly' },
                  { value: 'yearly', label: 'Yearly' },
                ]}
                onChange={(e) => set({ period: e.currentTarget.value as PricingDraft['period'] })}
              />
            </Field>
            {d.period === 'yearly' && number('renewMonth', 'Renews in month')}
            {number('renewDay', 'Renews on day')}
            <Field label="Weigh the use with" hint="The rate card that splits the fee between the sessions.">
              <Select
                value={d.weighCard}
                options={cards('The card of the models', d.weighCard)}
                onChange={(e) => set({ weighCard: e.currentTarget.value })}
              />
            </Field>
          </>
        )}
        {d.kind === 'card' && (
          <>
            <Field label="Rate card">
              <Select
                value={d.card}
                options={cards('The card of the models', d.card)}
                onChange={(e) => set({ card: e.currentTarget.value })}
              />
            </Field>
            {number('discount', 'Discount in percent')}
          </>
        )}
        <FormError text={error} />
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main">
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  )
}
