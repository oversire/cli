// The view of an epic table: its filters and its order.
import { hasWords } from '../../shell/keys'
import type { Sort } from '../../ui/Table'

export type TableView = { q: string; part: string; state: string; sort: Sort }

// id is also the id of the column. down is the direction of the first click.
export type Order<T> = {
  id: string
  label: string
  down?: boolean
  value(row: T): string | number | undefined
}

export type ViewSpec<T> = {
  orders: Order<T>[]
  first: Sort
  states: [value: string, label: string][]
  stateOf(row: T): string
  partsOf(row: T): string[]
  words(row: T): string[]
  tie(a: T, b: T): number
}

export type Option = { value: string; label: string; count: number }

const natural = new Intl.Collator(undefined, { numeric: true })

const sortText = (s: Sort) => `${s.down ? '-' : ''}${s.by}`

function sortOf<T>(spec: ViewSpec<T>, text: string | null): Sort | undefined {
  const down = text?.startsWith('-') ?? false
  const by = down ? text?.slice(1) : text
  return spec.orders.some((o) => o.id === by) ? { by: by as string, down } : undefined
}

const stateOf = <T>(spec: ViewSpec<T>, text: string | null) =>
  spec.states.find(([value]) => value === text)?.[0]

type From = { query: URLSearchParams; saved: string; held?: Pick<TableView, 'q' | 'part'>; back: boolean }

// The view at the open of a tab. On Back, the preference has the order and the state, not the old URL.
export function openView<T>(spec: ViewSpec<T>, { query, saved, held, back }: From): TableView {
  const preference = new URLSearchParams(saved)
  const from = back ? [preference] : [query, preference]
  const first = <V>(read: (p: URLSearchParams) => V | undefined) =>
    from.map(read).find((v) => v !== undefined)
  return {
    q: query.get('q') ?? held?.q ?? '',
    part: query.get('part') ?? held?.part ?? '',
    state: first((p) => stateOf(spec, p.get('state'))) ?? '',
    sort: first((p) => sortOf(spec, p.get('sort'))) ?? spec.first,
  }
}

// The patch of the URL. A default value is not in the URL.
export function viewQuery<T>(spec: ViewSpec<T>, view: TableView) {
  const sort = sortText(view.sort)
  return {
    q: view.q || undefined,
    part: view.part || undefined,
    sort: sort === sortText(spec.first) ? undefined : sort,
    state: view.state || undefined,
  }
}

// The preference: the order and the state, for all epics.
export function savedView<T>(spec: ViewSpec<T>, view: TableView): string {
  const { sort, state } = viewQuery(spec, view)
  return new URLSearchParams({ ...(sort && { sort }), ...(state && { state }) }).toString()
}

const empty = (v: string | number | undefined) => v === undefined || v === ''

// A row with no value stays at the end in both directions.
export function tableRows<T>(rows: T[], spec: ViewSpec<T>, view: TableView): T[] {
  const order = spec.orders.find((o) => o.id === view.sort.by)
  const compare = (a: T, b: T) => {
    const x = order?.value(a)
    const y = order?.value(b)
    if (empty(x) || empty(y)) return Number(empty(x)) - Number(empty(y))
    const d = typeof x === 'number' && typeof y === 'number' ? x - y : natural.compare(String(x), String(y))
    return view.sort.down ? -d : d
  }
  return rows
    .filter(
      (r) =>
        (!view.state || spec.stateOf(r) === view.state) &&
        (!view.part || spec.partsOf(r).includes(view.part)) &&
        hasWords(view.q, ...spec.words(r)),
    )
    .sort((a, b) => compare(a, b) || spec.tie(a, b))
}

// The options of the two filters, with the counts of all rows. The selected value stays.
export function optionsOf<T>(rows: T[], spec: ViewSpec<T>, view: TableView) {
  const states: Option[] = spec.states
    .map(([value, label]) => ({ value, label, count: rows.filter((r) => spec.stateOf(r) === value).length }))
    .filter((o) => o.count > 0 || o.value === view.state)
  const counts = new Map<string, number>(view.part ? [[view.part, 0]] : [])
  for (const part of rows.flatMap((r) => spec.partsOf(r))) counts.set(part, (counts.get(part) ?? 0) + 1)
  const parts: Option[] = [...counts]
    .sort(([a], [b]) => natural.compare(a, b))
    .map(([value, count]) => ({ value, label: value, count }))
  return { states, parts }
}
