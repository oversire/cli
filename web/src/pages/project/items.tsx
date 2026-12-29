// The tab "Items" of a project. The group, the filters and the closed groups are in the URL.

import type { VNode } from 'preact'
import { useResource } from '../../api/resource'
import type { ItemRow as Item } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Rows } from '../../ui/Rows'
import { Segmented } from '../../ui/Segmented'
import { TextInput } from '../../ui/TextInput'
import { ItemRow } from '../work-kit/ItemRow'
import { NoItems } from '../work-kit/NoItems'
import { people } from '../work-kit/reads'
import { useEpics, useItems, useMarks, useStates } from './data'
import { type Group, groups, listRows, SHOW, words } from './model'

type SectionProps = { group: Group; shut: boolean; toggle(): void; row(item: Item): VNode }

function GroupSection({ group, shut, toggle, row }: SectionProps) {
  return (
    <section>
      <h2 class="sec">
        <button
          type="button"
          class="project-fold"
          aria-expanded={!shut}
          data-fid={`fold:${group.id}`}
          onClick={toggle}
        >
          <span aria-hidden="true">{shut ? '▸' : '▾'}</span>
          {group.title}
          <span class="count">{group.rows.length}</span>
        </button>
      </h2>
      {!shut && (
        <Rows label={group.title} cols="item">
          {group.rows.map(row)}
        </Rows>
      )}
    </section>
  )
}

const csv = (list: string[]) => (list.length ? list.join() : undefined)

export function Items({ params, query }: RouteProps) {
  const key = (params.key ?? '').toUpperCase()
  const items = useItems(key)
  const states = useStates(key)
  const epics = useEpics(key)
  const marks = useMarks(key)
  const team = useResource(`project-people:${key}`, () => people(key), ['state/feed'])
  const by = query.get('by') === 'epic' ? 'epic' : 'state'
  const show = words(query.get('show'))
  const closed = words(query.get('closed'))
  const text = query.get('q') ?? ''
  const me = team.data.value?.find((p) => p.me)?.name ?? ''

  const rows = listRows(items.rows, show, { me, sessions: marks.sessions, failing: marks.urgent, text })
  const list = groups(
    rows,
    states.data.value ?? [],
    by === 'epic' ? (epics.data.value ?? []).map((e) => ({ id: e.shortId, name: e.title })) : undefined,
  )
  const all = list.every((g) => closed.includes(g.id))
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
          onChange={(v) => setQuery({ by: v === 'epic' ? v : undefined, closed: undefined })}
          options={[
            { value: 'state', label: 'By state' },
            { value: 'epic', label: 'By epic' },
          ]}
        />
        <Chips label="Show" options={SHOW} value={show} onChange={(v) => setQuery({ show: csv(v) })} />
        <span class="grow" />
        {list.length > 0 && (
          <Button
            small
            kind="ghost"
            onClick={() => setQuery({ closed: all ? undefined : csv(list.map((g) => g.id)) })}
          >
            {all ? 'Expand all' : 'Collapse all'}
          </Button>
        )}
      </div>
      <Pane keys={rows.map((r) => r.key)}>
        {items.more && <p class="s m">The list does not have all items. Open the tracker for the others.</p>}
        <Loaded of={states}>
          {() => (
            <Loaded of={items.open}>
              {() => (
                <>
                  {!list.length && <NoItems text={text} />}
                  {list.map((g) => (
                    <GroupSection
                      key={`${by}:${g.id}`}
                      group={g}
                      shut={closed.includes(g.id)}
                      toggle={() =>
                        setQuery({
                          closed: csv(
                            closed.includes(g.id) ? closed.filter((c) => c !== g.id) : [...closed, g.id],
                          ),
                        })
                      }
                      row={(item) => (
                        <ItemRow
                          key={item.key}
                          item={item}
                          marks={marks}
                          now={now}
                          changed={() => void items.reload()}
                        />
                      )}
                    />
                  ))}
                </>
              )}
            </Loaded>
          )}
        </Loaded>
      </Pane>
    </>
  )
}
