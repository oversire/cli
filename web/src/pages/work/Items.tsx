import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Segmented } from '../../ui/Segmented'
import { Switch } from '../../ui/Switch'
import { TextInput } from '../../ui/TextInput'
import { ItemRow } from '../work-kit/ItemRow'
import { filterRows, groupWork } from '../work-kit/item'
import { NoItems } from '../work-kit/NoItems'
import { useItems, useSessions } from '../work-kit/reads'
import { useCleanup, useNeeds, usePlans, useQueue } from './data'
import { marksOf } from './model'

export function ItemsTab({ query }: RouteProps) {
  const mine = query.get('mine') === '1'
  const by = query.get('by') === 'project' ? 'project' : 'state'
  const text = query.get('q') ?? ''
  const allDone = query.get('done') === '1'
  const items = useItems(mine)
  const needs = useNeeds()
  const sessions = useSessions()
  const queue = useQueue()
  const cleanup = useCleanup()
  const plans = usePlans()
  const marks = marksOf(
    needs.data.value?.rows ?? [],
    sessions.data.value ?? [],
    queue.data.value,
    cleanup.data.value?.items ?? {},
  )
  const now = new Date()
  return (
    <>
      <div class="tools">
        <TextInput
          type="search"
          aria-label="Filter the items"
          placeholder="Filter the items"
          value={text}
          onInput={(e) => setQuery({ q: e.currentTarget.value || undefined })}
        />
        <Segmented
          label="Group by"
          value={by}
          options={[
            { value: 'state', label: 'State' },
            { value: 'project', label: 'Project' },
          ]}
          onChange={(v) => setQuery({ by: v === 'project' ? v : undefined })}
        />
        <Segmented
          label="Assignee"
          value={mine ? 'mine' : 'all'}
          options={[
            { value: 'all', label: 'All' },
            { value: 'mine', label: 'Mine' },
          ]}
          onChange={(v) => setQuery({ mine: v === 'mine' ? '1' : undefined })}
        />
        <Switch
          label="Show done"
          checked={allDone}
          onChange={(on) => setQuery({ done: on ? '1' : undefined })}
        />
      </div>
      <Pane keys={items.data.value?.rows.map((r) => r.key) ?? []}>
        <Loaded of={items}>
          {(data) => {
            // A text also finds the done items.
            const groups = groupWork(filterRows(data.rows, { text }), {
              by,
              marks,
              now,
              allDone: allDone || text.trim() !== '',
            })
            return (
              <div class="work-groups">
                {data.cut && <p class="note">The list is not complete. The daemon cut it.</p>}
                {groups.length === 0 && <NoItems text={text} />}
                {groups.map((g) => (
                  <Section key={g.id} title={g.title} count={g.rows.length}>
                    <Rows label={g.title} cols="item">
                      {g.rows.map((r) => (
                        <ItemRow
                          key={r.key}
                          item={r}
                          marks={marks}
                          now={now}
                          plan={plans.data.value?.has(r.key) ?? false}
                          changed={() => void items.reload()}
                        />
                      ))}
                    </Rows>
                  </Section>
                ))}
              </div>
            )
          }}
        </Loaded>
      </Pane>
    </>
  )
}
