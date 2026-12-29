// The tab "Changes" of an epic: the reviews and the pull requests of the members.
import { get } from '../../api/client'
import { useResource } from '../../api/resource'
import type { PullRow } from '../../api/wire/ci'
import type { ReviewLinks, ReviewState, ReviewsPage } from '../../api/wire/review'
import { registry } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { buttonClass } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Loaded } from '../../ui/Loaded'
import { Pane } from '../../ui/Pane'
import { Row, Rows } from '../../ui/Rows'
import type { StatusKind } from '../../ui/StatusGlyph'
import { read } from '../work-kit/reads'
import { withEpic } from './body'
import { type Change, changes } from './model'

const STATES: Record<ReviewState, [StatusKind, string]> = {
  ready: ['you', 'Ready for review'],
  waiting: ['wait', 'The agent works'],
  conflict: ['fail', 'Merge conflict'],
  merged: ['pass', 'Merged'],
}

function Out({ url, label }: { url: string; label: string }) {
  return (
    <a class={buttonClass('default', true)} href={url} target="_blank" rel="noopener noreferrer">
      {label}
    </a>
  )
}

// The Arbor links of a merged change.
function Landed({ k }: { k: string }) {
  const links = useResource(
    `epic-links:${k}`,
    (signal) => get<ReviewLinks>(`/v1/reviews/${encodeURIComponent(k)}/links`, { signal }),
    ['state/reviews'],
  )
  return (
    <>
      {links.data.value?.landed.map((l) => (
        <Out key={l.url} url={l.url} label={`Arbor: ${l.repo}`} />
      ))}
    </>
  )
}

function ChangeRow({ c }: { c: Change }) {
  const [state, word] = c.review ? STATES[c.review.state] : (['plan', 'Pull request'] as const)
  const pulls = c.pulls.map((p) => `${p.repo}#${p.number} ${p.state.toLowerCase()}`)
  return (
    <Row
      id={c.key}
      to={c.review && registry().has('work/review') ? `work/review/${c.key}` : `item/${c.key}`}
      title={c.title}
      k={c.key}
      state={state}
      cells={[<span class="fact">{[word, ...(c.approved ? ['approved'] : []), ...pulls].join(' · ')}</span>]}
      showActions
      actions={
        <>
          {c.review && c.merged && <Landed k={c.key} />}
          {c.pulls.map((p) => (
            <Out key={p.url} url={p.url} label={`#${p.number}`} />
          ))}
        </>
      }
    />
  )
}

export const Changes = withEpic(function ChangesBody({ view, query }) {
  const reviews = useResource(
    'epic-reviews',
    (signal) => get<ReviewsPage>('/v1/reviews', { query: { all: 1, merged: 1 }, signal }),
    ['state/reviews', 'state/group'],
  )
  const pulls = useResource(
    'epic-pulls',
    (signal) => read<{ prs: PullRow[] }>('pr.list', { limit: 200 }, signal),
    ['state/feed'],
  )
  const approved = query.get('approved') === '1'
  return (
    <>
      <div class="tools f end">
        <Checkbox
          label="Show approved"
          checked={approved}
          onChange={(on) => setQuery({ approved: on ? '1' : undefined })}
        />
      </div>
      <Pane keys={view.members.map((m) => m.key)}>
        <Loaded of={reviews}>
          {(page) => {
            // With no tracker pull requests, the reviews still show.
            const list = changes(view.members, page.reviews, pulls.data.value?.prs ?? [], approved)
            if (!list.length) return <p class="empty">No changes to show.</p>
            return (
              <Rows label="Changes" cols="change">
                {list.map((c) => (
                  <ChangeRow key={c.key} c={c} />
                ))}
              </Rows>
            )
          }}
        </Loaded>
      </Pane>
    </>
  )
})
