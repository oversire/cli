// The page Prices: the rate cards. A change sends the whole card.
import { useState } from 'preact/hooks'
import { send } from '../../../api/client'
import type { Resource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { PricesPage, RateCardView } from '../../../api/wire/prices'
import type { RateCard, RateRow } from '../../../api/wire/store'
import { ask } from '../../../ui/ask'
import { Button } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { Select } from '../../../ui/Select'
import { TextArea } from '../../../ui/TextArea'
import { TextInput } from '../../../ui/TextInput'
import { toast } from '../../../ui/toast'
import { act, failure, saveWhole, useGet, write } from './api'
import {
  copyDay,
  dateTime,
  num,
  plural,
  RATES,
  type RowDraft,
  rowDraft,
  rowOf,
  rowsOn,
  slug,
  usd,
  withoutRow,
  withRow,
} from './model'
import { FormError, Item, List, TextRow } from './parts'

const path = (id: string) => `/v1/prices/cards/${encodeURIComponent(id)}` as const

// A new card has no time of change yet.
function saveCard(card: Omit<RateCard, 'updatedAt'>, opened: RateCard | undefined) {
  return saveWhole({
    path: path(card.id),
    opened,
    pick: (v) => (v as RateCardView).card,
    body: card,
    taken: `A card with the id ${card.id} exists. Use another name.`,
  })
}

export function Prices() {
  const page = useGet<PricesPage>('/v1/prices')
  return <Loaded of={page}>{(d) => <Cards data={d} page={page} />}</Loaded>
}

type Open = { kind: 'row'; row: Partial<RateRow>; old?: RateRow } | { kind: 'card' } | { kind: 'date' }

function Cards({ data, page }: { data: PricesPage; page: Resource<PricesPage> }) {
  const [chosen, setChosen] = useState<string>()
  const [chosenDay, setDay] = useState<string>()
  const [open, setOpen] = useState<Open>()
  const view = data.cards.find((c) => c.card.id === chosen) ?? data.cards[0]
  const card = view?.card
  const today = new Date().toLocaleDateString('sv-SE') // YYYY-MM-DD
  const days = [...(view?.dates ?? [])].sort()
  const day =
    chosenDay && days.includes(chosenDay)
      ? chosenDay
      : (days.filter((d) => d <= today).at(-1) ?? days.at(-1) ?? today)
  const rows = card ? rowsOn(card, day) : []
  const off = !canWrite.value
  const close = () => setOpen(undefined)

  return (
    <>
      <Unpriced
        models={data.unpriced}
        off={off || !card}
        onAdd={(model) => setOpen({ kind: 'row', row: { model, validFrom: day } })}
      />
      <Section
        title="Rate card"
        end={
          <Button small icon="plus" disabled={off} onClick={() => setOpen({ kind: 'card' })}>
            New card
          </Button>
        }
      >
        <div class="ag-cols">
          <Field label="Card">
            <Select
              value={card?.id ?? ''}
              options={data.cards.map((c) => ({
                value: c.card.id,
                label: [c.card.name, c.builtIn && 'built in', c.edited && 'changed']
                  .filter(Boolean)
                  .join(' · '),
              }))}
              onChange={(e) => setChosen(e.currentTarget.value)}
            />
          </Field>
          <Field label="Valid from">
            <Select
              value={day}
              options={
                days.length
                  ? days.map((d) => ({ value: d, label: d }))
                  : [{ value: day, label: 'No rates yet' }]
              }
              onChange={(e) => setDay(e.currentTarget.value)}
            />
          </Field>
        </div>
        {view && <CardRates view={view} day={day} rows={rows} page={page} onOpen={setOpen} />}
        {view && (
          <CardTools
            view={view}
            cards={data.cards}
            page={page}
            hasRows={rows.length > 0}
            onRow={() => setOpen({ kind: 'row', row: { validFrom: day } })}
            onDate={() => setOpen({ kind: 'date' })}
            onImported={setChosen}
          />
        )}
      </Section>
      {open?.kind === 'row' && card && (
        <RowForm card={card} row={open.row} old={open.old} page={page} onClose={close} />
      )}
      {open?.kind === 'card' && (
        <CardForm
          page={page}
          onClose={close}
          onSaved={(id) => {
            setChosen(id)
            close()
          }}
        />
      )}
      {open?.kind === 'date' && card && (
        <DateForm
          card={card}
          rows={rows}
          page={page}
          onClose={close}
          onSaved={(to) => {
            setDay(to)
            close()
          }}
        />
      )}
    </>
  )
}

type ToolsProps = {
  view: RateCardView
  cards: RateCardView[]
  page: Resource<PricesPage>
  hasRows: boolean
  onRow(): void
  onDate(): void
  onImported(id: string): void
}

function CardTools({ view, cards, page, hasRows, onRow, onDate, onImported }: ToolsProps) {
  const [error, setError] = useState<string>()
  const [json, setJSON] = useState<string>()
  const off = !canWrite.value

  const importFile = async (input: HTMLInputElement) => {
    const file = input.files?.[0]
    input.value = ''
    if (!file) return
    setError(undefined)
    try {
      const { updatedAt: _, ...next } = JSON.parse(await file.text()) as RateCard
      const known = cards.find((c) => c.card.id === next.id)
      const yes =
        !known ||
        (await ask({
          title: `Replace the card ${known.card.name}?`,
          body: 'The file replaces all its rates.',
          yes: 'Replace',
          risk: true,
        }))
      if (!yes) return
      const put = () => send('PUT', `${path(next.id)}?via=import`, next)
      if (await act(`Imported ${next.name}`, put, page)) onImported(next.id)
    } catch (err) {
      setError(`The file is not a rate card. ${failure(err)}`)
    }
  }

  const copy = async () => {
    const text = JSON.stringify(view.card, null, 2)
    try {
      await navigator.clipboard.writeText(text)
      toast({ title: 'Copied the JSON of the card', state: 'pass' })
    } catch {
      // A page on plain HTTP has no clipboard.
      setJSON(text)
    }
  }

  return (
    <>
      <div class="f ag-bar">
        <Button small disabled={off} onClick={onRow}>
          Add model
        </Button>
        <Button small disabled={off || !hasRows} onClick={onDate}>
          New rates from a date
        </Button>
        <label class="btn sm ag-file">
          Import JSON
          <input
            type="file"
            class="sr"
            accept="application/json,.json"
            disabled={off}
            onChange={(e) => void importFile(e.currentTarget)}
          />
        </label>
        <Button small onClick={() => void copy()}>
          Copy JSON
        </Button>
        {(!view.builtIn || view.edited) && (
          <Button small kind="risk" disabled={off} onClick={() => void removeCard(view, page)}>
            {view.builtIn ? 'Reset to built-in' : 'Remove card'}
          </Button>
        )}
      </div>
      <FormError text={error} />
      {json !== undefined && (
        <Dialog title="JSON of the card" onClose={() => setJSON(undefined)} width={640}>
          <Field label="Select all and copy">
            <TextArea rows={14} readOnly autoFocus value={json} onFocus={(e) => e.currentTarget.select()} />
          </Field>
        </Dialog>
      )}
    </>
  )
}

async function removeCard(v: RateCardView, page: Resource<PricesPage>) {
  const reset = v.builtIn
  const yes = await ask({
    title: reset ? `Reset ${v.card.name} to the built-in prices?` : `Remove ${v.card.name}?`,
    body: reset
      ? 'OverSire drops your changes of this card.'
      : 'The daemon refuses when an account uses the card.',
    yes: reset ? 'Reset' : 'Remove',
    risk: true,
  })
  if (yes)
    await act(reset ? 'Reset the card' : 'Removed the card', () => send('DELETE', path(v.card.id)), page)
}

type UnpricedProps = { models: PricesPage['unpriced']; off: boolean; onAdd(model: string): void }

function Unpriced({ models, off, onAdd }: UnpricedProps) {
  if (!models.length) return null
  return (
    <Section title="Models with no price" count={models.length}>
      <List label="Models with no price">
        {models.map((u) => (
          <Item
            key={u.model}
            title={<b>{u.model}</b>}
            sub={`${u.tokens.toLocaleString('en-US')} tokens on ${plural(u.accounts.length, 'account')}. Its cost is not counted.`}
          >
            <Button small disabled={off} onClick={() => onAdd(u.model)}>
              Add its price
            </Button>
          </Item>
        ))}
      </List>
    </Section>
  )
}

type RatesProps = {
  view: RateCardView
  day: string
  rows: RateRow[]
  page: Resource<PricesPage>
  onOpen(open: Open): void
}

// The fields of one card and its prices on one day.
function CardRates({ view, rows, page, onOpen }: RatesProps) {
  const { card } = view
  const off = !canWrite.value
  // An empty value removes the field.
  const put = (done: string, field: 'discountPct' | 'baseModel', value: string) =>
    void act(
      done,
      async () => {
        const { [field]: _, ...rest } = card
        const next = field === 'baseModel' ? value : value && num('The discount', value)
        await saveCard(value ? { ...rest, [field]: next } : rest, card)
      },
      page,
    )
  return (
    <>
      <p class="s m">
        {view.usedBy.length ? `Used by ${view.usedBy.join(', ')}.` : 'No account uses this card.'}
        {card.updatedAt && !view.builtIn ? ` Changed ${dateTime(String(card.updatedAt))}.` : ''}
      </p>
      <div class="fm">
        <TextRow
          label="Discount for all models (%)"
          type="number"
          value={String(card.discountPct ?? '')}
          onSave={(v) => put('Saved the discount', 'discountPct', v.trim())}
        />
        <TextRow
          label="Base model"
          help="Its input price is the weight of a model with no price."
          value={card.baseModel ?? ''}
          onSave={(v) => put('Saved the base model', 'baseModel', v.trim())}
        />
      </div>
      {!rows.length && <p class="empty">This card has no model on this day.</p>}
      <List label={`Prices of ${card.name}`}>
        {rows.map((r) => (
          <Item
            key={r.model}
            title={<b>{r.model}</b>}
            sub={[...RATES.map(([key, label]) => `${label.toLowerCase()} ${usd(r[key])}`), r.note]
              .filter(Boolean)
              .join(' · ')}
          >
            <Button
              small
              disabled={off}
              aria-label={`Edit the price of ${r.model}`}
              onClick={() => onOpen({ kind: 'row', row: r, old: r })}
            >
              Edit
            </Button>
          </Item>
        ))}
      </List>
    </>
  )
}

// One form of a dialog that saves a card.
function useCardSave(page: Resource<PricesPage>) {
  const [error, setError] = useState<string>()
  const save = async (done: string, run: () => Promise<unknown>, then: () => void) => {
    const failed = await write(done, run, page)
    if (failed) setError(failed)
    else then()
  }
  return { error, save }
}

function Buttons({ onClose }: { onClose(): void }) {
  return (
    <div class="f end">
      <Button kind="ghost" onClick={onClose}>
        Cancel
      </Button>
      <Button type="submit" kind="main">
        Save
      </Button>
    </div>
  )
}

type RowFormProps = {
  card: RateCard
  row: Partial<RateRow>
  old: RateRow | undefined
  page: Resource<PricesPage>
  onClose(): void
}

function RowForm({ card, row, old, page, onClose }: RowFormProps) {
  // The card that the form opened with. A save compares with it.
  const [opened] = useState(card)
  const [d, setDraft] = useState(() => rowDraft(row))
  const { error, save } = useCardSave(page)
  const field = (key: keyof RowDraft, label: string, more: object = {}) => (
    <Field label={label}>
      <TextInput
        {...more}
        value={d[key]}
        onInput={(e) => {
          const value = e.currentTarget.value
          setDraft((now) => ({ ...now, [key]: value }))
        }}
      />
    </Field>
  )
  return (
    <Dialog title={old ? `Price of ${old.model}` : `New model on ${card.name}`} onClose={onClose}>
      <form
        class="ag-form"
        onSubmit={(e) => {
          e.preventDefault()
          void save('Saved the price', async () => saveCard(withRow(opened, rowOf(d), old), opened), onClose)
        }}
      >
        <div class="ag-cols">
          {field('model', 'Model', { required: true, autocomplete: 'off' })}
          {field('validFrom', 'Valid from', { type: 'date', required: true })}
          {RATES.map(([key, label]) => (
            <div key={key}>{field(key, label, { inputMode: 'decimal', required: true })}</div>
          ))}
        </div>
        {field('note', 'Note')}
        <FormError text={error} />
        {old && (
          <Button
            kind="risk"
            small
            onClick={() =>
              void save('Removed the price', () => saveCard(withoutRow(opened, old), opened), onClose)
            }
          >
            Remove this price
          </Button>
        )}
        <Buttons onClose={onClose} />
      </form>
    </Dialog>
  )
}

type CardFormProps = { page: Resource<PricesPage>; onClose(): void; onSaved(id: string): void }

function CardForm({ page, onClose, onSaved }: CardFormProps) {
  const [name, setName] = useState('')
  const { error, save } = useCardSave(page)
  const id = slug(name)
  return (
    <Dialog title="New rate card" onClose={onClose}>
      <form
        class="ag-form"
        onSubmit={(e) => {
          e.preventDefault()
          void save(
            `Added the card ${name}`,
            async () => {
              if (!id) throw new Error('The name needs a letter or a digit.')
              await saveCard({ id, name: name.trim(), rows: [] }, undefined)
            },
            () => onSaved(id),
          )
        }}
      >
        <Field label="Name" hint="A card holds the price of each model. Name it after the provider.">
          <TextInput value={name} required onInput={(e) => setName(e.currentTarget.value)} />
        </Field>
        <FormError text={error} />
        <Buttons onClose={onClose} />
      </form>
    </Dialog>
  )
}

type DateFormProps = {
  card: RateCard
  rows: RateRow[]
  page: Resource<PricesPage>
  onClose(): void
  onSaved(day: string): void
}

function DateForm({ card, rows, page, onClose, onSaved }: DateFormProps) {
  const [opened] = useState(card)
  const [to, setTo] = useState('')
  const { error, save } = useCardSave(page)
  return (
    <Dialog title="New rates from a date" onClose={onClose}>
      <form
        class="ag-form"
        onSubmit={(e) => {
          e.preventDefault()
          void save(
            `Added the rates from ${to}`,
            async () => saveCard(copyDay(opened, rows, to), opened),
            () => onSaved(to),
          )
        }}
      >
        <Field label="First day" hint="The prices of the shown day copy to it. Change them after.">
          <TextInput type="date" value={to} required onInput={(e) => setTo(e.currentTarget.value)} />
        </Field>
        <FormError text={error} />
        <Buttons onClose={onClose} />
      </form>
    </Dialog>
  )
}
