// The list of the pull requests.
import { canWrite } from '../../api/session'
import type { CIRunView, PullRow } from '../../api/wire/ci'
import type { RouteProps } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { Button } from '../../ui/Button'
import { Chips } from '../../ui/Chips'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Pane } from '../../ui/Pane'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Segmented } from '../../ui/Segmented'
import { useData } from '../runs/data'
import { RunDialogs } from '../runs/dialogs'
import { plural } from '../runs/model'
import { approve, fix, PullDialogs, show } from './actions'
import { checkRuns, pulls } from './data'
import { age, checkState, decision, isOpen, owner, type PullState, pullPath, size, stateOf } from './model'

// `runs` has no value until the checks are read: no merge before that.
function Actions({ pr, runs }: { pr: PullRow; runs: CIRunView[] | undefined }) {
  if (!canWrite.value || !isOpen(pr) || !runs) return null
  const { failed } = checkState(pr, runs)
  return (
    <>
      {failed && (
        <Button small onClick={() => fix(pr, failed)}>
          Fix
        </Button>
      )}
      {!failed && !pr.draft && (
        <Button small onClick={() => show('pr.merge', pr)}>
          Merge
        </Button>
      )}
      {!pr.mine && pr.review !== 'APPROVED' && (
        <Button small onClick={() => void approve(pr)}>
          Approve
        </Button>
      )}
    </>
  )
}

function Entry({ pr, runs }: { pr: PullRow; runs: CIRunView[] | undefined }) {
  const checks = runs && checkState(pr, runs)
  const facts = [
    `${pr.repo}#${pr.number}`,
    pr.author,
    pr.head,
    size(pr),
    age(pr.updatedAt, Date.now()),
    decision(pr),
    checks && !checks.state && checks.word,
  ]
  return (
    <Row
      id={`${pr.repo}#${pr.number}`}
      to={pullPath(pr)}
      title={pr.title}
      {...(checks ? { state: checks.state ?? 'idle' } : { lead: null })}
      ticket={pr.item ?? ''}
      sub={facts.filter(Boolean).join(' · ')}
      actions={<Actions pr={pr} runs={runs} />}
      showActions
    />
  )
}

const NAMES: Record<PullState, string> = { open: 'Open', merged: 'Merged', closed: 'Closed' }

export function ListPage({ query }: RouteProps) {
  const list = useData(pulls())
  const state = stateOf(query.get('state'))
  const picked = query.get('orgs')?.split(',').filter(Boolean) ?? []
  const all = list.data.value ?? []
  const mine = all.filter((p) => !picked.length || picked.includes(owner(p)))
  const rows = mine.filter((p) => p.state === state.toUpperCase())
  const repos = [...new Set(rows.map((p) => p.repo))].sort()
  const runs = useData(checkRuns(repos.map((repo) => ({ repo })))).data.value
  const groups = [
    { title: 'Review requests', rows: rows.filter((p) => !p.mine) },
    { title: 'My pull requests', rows: rows.filter((p) => p.mine) },
  ].filter((g) => g.rows.length)
  return (
    <div class="pg fix pulls">
      <PageHead
        title={list.data.value ? plural(mine.filter(isOpen).length, 'open pull request') : 'Pull requests'}
        answer={
          state === 'open'
            ? 'OverSire links a pull request to its item by the branch or the key.'
            : 'OverSire keeps a merged or closed pull request for 24 hours.'
        }
      />
      <div class="tools run-filters">
        <Segmented
          label="State"
          options={Object.entries(NAMES).map(([value, label]) => ({ value, label }))}
          value={state}
          onChange={(v) => setQuery({ state: v === 'open' ? undefined : v })}
        />
        <Chips
          label="Organization"
          options={[...new Set(all.map(owner))].sort().map((o) => ({ value: o, label: o }))}
          value={picked}
          onChange={(next) => setQuery({ orgs: next.length ? next.join(',') : undefined })}
        />
      </div>
      <Pane>
        <Loaded of={list}>
          {() => (
            <>
              {groups.length === 0 && <p class="empty">No {state} pull request.</p>}
              {groups.map((g) => (
                <Section key={g.title} title={g.title} count={g.rows.length}>
                  <Rows label={g.title} cols="pull">
                    {g.rows.map((pr) => (
                      <Entry key={`${pr.repo}#${pr.number}`} pr={pr} runs={runs} />
                    ))}
                  </Rows>
                </Section>
              ))}
            </>
          )}
        </Loaded>
      </Pane>
      <PullDialogs />
      <RunDialogs />
    </div>
  )
}
