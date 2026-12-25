import { canWrite, session } from '../../../api/session'
import type { DaemonReposPage } from '../../../api/wire/daemon'
import type { RouteProps } from '../../../shell/registry'
import { setQuery } from '../../../shell/router'
import { Button } from '../../../ui/Button'
import { Checkbox } from '../../../ui/Checkbox'
import { Loaded } from '../../../ui/Loaded'
import { listKeys } from '../../../ui/roving'
import { Section } from '../../../ui/Section'
import { Segmented } from '../../../ui/Segmented'
import { StatusGlyph } from '../../../ui/StatusGlyph'
import { act, runAction, useAction, useGet } from '../agents/api'
import { FormError } from '../agents/parts'
import { HomeOnly } from '../frame/HomeOnly'
import { SettingsBody, useSettings } from '../frame/useSettings'
import {
  addable,
  fixable,
  HOOK_WORDS,
  type Hook,
  isLive,
  type Owner,
  type OwnerGroup,
  ownerGroups,
  type RepoFilter,
  read,
} from './model'

const FILTERS: { value: RepoFilter; label: string }[] = [
  { value: 'all', label: 'All' },
  { value: 'tracked', label: 'Tracked' },
  { value: 'problems', label: 'Problems' },
]

// Up and Down move between the repositories.
const keys = (e: KeyboardEvent) =>
  listKeys(e, [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>('input')])

type OwnerProps = { group: OwnerGroup; run(id: string, args: object): void }

function HookState({ hook, run }: { hook: Hook; run: OwnerProps['run'] }) {
  return (
    <span class="f s" title={[hook.detail, hook.hint].filter(Boolean).join('. ')}>
      <StatusGlyph state={isLive(hook) ? 'pass' : hook.state === 'error' ? 'fail' : 'warn'} />
      {HOOK_WORDS[hook.state] ?? hook.state}
      {fixable(hook) && (
        <HomeOnly>
          <Button
            small
            aria-label={`Repair the webhook of ${hook.target}`}
            disabled={!canWrite.value}
            onClick={() => run('cloud.repairHooks', { targets: [hook.target] })}
          >
            Fix
          </Button>
        </HomeOnly>
      )}
    </span>
  )
}

function OwnerRepos({ group: g, run }: OwnerProps) {
  const off = !canWrite.value
  return (
    <Section
      title={g.login}
      end={
        <>
          <span class="s m">
            {g.all ? `All ${g.total}, with new repositories` : `${g.tracked} of ${g.total} tracked`}
          </span>
          <Button
            small
            disabled={off}
            onClick={() => run(g.all ? 'repo.untrack' : 'repo.track', { owner: g.login, all: true })}
          >
            {g.all ? 'Untrack all' : 'Track all'}
          </Button>
          <Button small disabled={off} onClick={() => run('repo.catalogRefresh', { owner: g.login })}>
            Read again
          </Button>
        </>
      }
    >
      <FormError text={g.error} />
      {g.all && <p class="s m">Untrack all to pick single repositories.</p>}
      <ul class="rows" aria-label={`Repositories of ${g.login}`} onKeyDown={keys}>
        {g.repos.map((r) => (
          <li key={r.repo} class="row gen-repo">
            <Checkbox
              label={r.repo}
              checked={r.tracked}
              disabled={off || g.all}
              onChange={(on) => run(on ? 'repo.track' : 'repo.untrack', { repo: r.repo })}
            />
            <span class="grow" />
            {r.tracked && r.hook && <HookState hook={r.hook} run={run} />}
          </li>
        ))}
      </ul>
    </Section>
  )
}

function Watched({ query }: { query: URLSearchParams }) {
  const book = useSettings('repos')
  const available = useAction<{ owners: Owner[] }>('repo.available')
  // With no cloud the read fails: the rows then show no webhook.
  const hooks = useAction<{ hooks: Hook[] }>('cloud.hooks')
  const filter = FILTERS.find((f) => f.value === query.get('filter'))?.value ?? 'all'
  const text = query.get('q') ?? ''
  const run = (id: string, args: object) =>
    void act('', () => runAction(id, args), available, book.book, hooks)

  return (
    <SettingsBody of={book.book} page="repos">
      {({ value, hash }) => {
        const tracked = (read(value, 'repos') ?? []) as string[]
        const orgs = (read(value, 'orgs') ?? []) as string[]
        return (
          <Loaded of={available}>
            {(d) => {
              const all = hooks.data.value?.hooks ?? []
              const groups = ownerGroups(d.owners, all, orgs, filter, text)
              const unknown = addable(d.owners, tracked, text)
              const counted = FILTERS.map((f) => {
                const rows = ownerGroups(d.owners, all, orgs, f.value, '').flatMap((g) => g.repos)
                return { value: f.value, label: `${f.label} ${rows.length}` }
              })
              return (
                <>
                  <div class="f gen-bar">
                    <input
                      type="search"
                      class="inp grow"
                      aria-label="Filter the repositories, or type owner/repo to add"
                      placeholder="Filter, or type owner/repo to add"
                      value={text}
                      onInput={(e) => setQuery({ q: e.currentTarget.value || undefined })}
                    />
                    <Segmented
                      label="Show"
                      options={counted}
                      value={filter}
                      onChange={(v) => setQuery({ filter: v === 'all' ? undefined : v })}
                    />
                    <Button disabled={!canWrite.value} onClick={() => run('repo.catalogRefresh', {})}>
                      Read again
                    </Button>
                  </div>
                  {unknown && (
                    <div class="note">
                      <span class="grow">{unknown} is in no list.</span>
                      <Button
                        small
                        disabled={!canWrite.value}
                        onClick={() => void book.patch({ ...value, repos: [...tracked, unknown] }, hash)}
                      >
                        Add {unknown}
                      </Button>
                    </div>
                  )}
                  {groups.map((g) => (
                    <OwnerRepos key={g.login} group={g} run={run} />
                  ))}
                  {!groups.length && <p class="empty">No repository matches.</p>}
                </>
              )
            }}
          </Loaded>
        )
      }}
    </SettingsBody>
  )
}

function Folders() {
  const repos = useGet<DaemonReposPage>('/v1/repos')
  return (
    <Section title={`Folders on ${session.value?.machine ?? 'this machine'}`}>
      <Loaded of={repos} empty={(d) => (d.repos.length ? undefined : 'No folder of a repository.')}>
        {(d) => (
          <ul class="rows">
            {d.repos.map((r) => (
              <li key={`${r.runtime}:${r.id}`} class="row tall">
                <div class="two">
                  <b>{r.name}</b>
                  <div class="s m cut">{r.path}</div>
                </div>
              </li>
            ))}
          </ul>
        )}
      </Loaded>
    </Section>
  )
}

export function Repos({ query }: RouteProps) {
  return (
    <>
      <Watched query={query} />
      <Folders />
    </>
  )
}
