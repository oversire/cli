import { useState } from 'preact/hooks'
import { errorText, get, send } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite, session } from '../../api/session'
import type { GroupWorktrees } from '../../api/wire/daemon'
import type { NeedsAct, NeedsList } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { navigate, setQuery } from '../../shell/router'
import { announce } from '../../ui/announce'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { copy } from '../../ui/LogView'
import { Menu, type MenuItem, openMenu } from '../../ui/Menu'
import { Pane } from '../../ui/Pane'
import { Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Select } from '../../ui/Select'
import { Switch } from '../../ui/Switch'
import { Tag } from '../../ui/Tag'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { act, read, run } from './calls'
import { useOptions } from './NewSession'
import { itemKey } from './newSessionModel'
import {
  type BulkRemoval,
  bulkRemoval,
  changes,
  guessText,
  type Lines,
  type Removal,
  removal,
  repoName,
  STATES,
  type Tree,
  trees,
} from './worktreesModel'
import './start.css'

type Data = { list: GroupWorktrees; lines: Lines; resume: NeedsAct[] }

async function load(signal: AbortSignal): Promise<Data> {
  const [list, lines, needs] = await Promise.all([
    read<GroupWorktrees>('worktree.list', {}, signal),
    read<{ items: Lines }>('worktree.lines', {}, signal),
    get<NeedsList>('/v1/needs', { signal }).catch(() => undefined),
  ])
  const limited = needs?.rows.filter((r) => r.kind === 'usageLimit') ?? []
  return { list, lines: lines.items, resume: limited.flatMap((r) => r.acts) }
}

type Ask = { kind: 'link' | 'make'; tree: Tree }

export function Worktrees({ query }: RouteProps) {
  const of = useResource('start.worktrees', load, [
    'state/sessions',
    'state/store',
    'kind/session.*',
    'kind/git.*',
    'kind/worktree.*',
  ])
  const [asked, setAsked] = useState<Ask>()
  const [busy, setBusy] = useState(false)
  const linked = query.get('linked') === '1'
  const reload = () => void of.reload()

  // Runs a removal after the user said yes.
  const remove = async (
    question: Removal | BulkRemoval,
    calls: { key: string; lines: string[]; force?: boolean }[],
    risk = false,
  ) => {
    if (!(await ask({ title: question.title, body: question.body, yes: 'Remove', risk }))) return
    setBusy(true)
    announce('Removing.')
    for (const args of calls) await run('worktree.remove', args)
    setBusy(false)
    reload()
  }

  return (
    <Loaded of={of}>
      {(data) => {
        const all = trees(data.list, data.lines)
        const rows = linked ? all.filter((t) => t.key) : all
        const bulk = canWrite.value ? bulkRemoval(rows, data.lines) : undefined
        // The link buttons make the button column wide, in each section.
        const linking = canWrite.value && rows.some((t) => t.state === 'unlinked')
        return (
          <>
            <div class="tools">
              <Switch
                label="Only worktrees with an item"
                checked={linked}
                onChange={(on) => setQuery({ linked: on ? '1' : undefined })}
              />
              <span class="grow" />
              {bulk && (
                <Button disabled={busy} onClick={() => void remove(bulk, bulk.calls)}>
                  {bulk.label}
                </Button>
              )}
            </div>
            <Pane class={linking ? 'start-trees linking' : 'start-trees'}>
              {data.list.machines.map(
                (m) =>
                  (m.offline || m.tooOld) && (
                    <p key={m.machine} class="note">
                      {m.offline
                        ? `${m.machine} is offline.`
                        : `The daemon on ${m.machine} is too old for this list.`}
                    </p>
                  ),
              )}
              {!rows.length && <p class="empty">No worktrees.</p>}
              {STATES.map(([state, title]) => {
                const group = rows.filter((t) => t.state === state)
                if (!group.length) return null
                return (
                  <Section key={state} title={title} count={group.length}>
                    <Rows label={title} cols="tree">
                      {group.map((t) => (
                        <TreeRow
                          key={`${t.machine}:${t.path}`}
                          tree={t}
                          resume={data.resume.find((a) =>
                            a.path?.startsWith(`/v1/sessions/${t.session}/resume`),
                          )}
                          busy={busy}
                          remove={(r) => void remove(r, [r.args], r.risk)}
                          ask={(kind) => setAsked({ kind, tree: t })}
                          reload={reload}
                        />
                      ))}
                    </Rows>
                  </Section>
                )
              })}
              {asked?.kind === 'link' && (
                <LinkDialog tree={asked.tree} onClose={() => setAsked(undefined)} done={reload} />
              )}
              {asked?.kind === 'make' && (
                <MakeDialog tree={asked.tree} onClose={() => setAsked(undefined)} done={reload} />
              )}
            </Pane>
          </>
        )
      }}
    </Loaded>
  )
}

const bind = (tree: Tree, key: string) =>
  run('item.bindWorktree', {
    key,
    worktree: tree.dir,
    machine: tree.machine,
    ...(tree.branch && { branch: tree.branch }),
  })

type RowProps = {
  tree: Tree
  resume: NeedsAct | undefined
  busy: boolean
  remove(r: Removal): void
  ask(kind: Ask['kind']): void
  reload(): void
}

const sessionPage = (t: Tree) => t.session && `session/${encodeURIComponent(t.session)}`

const copyPath = (path: string) =>
  copy(path).then(
    () => toast({ title: 'The path is copied', state: 'pass' }),
    (err) => toast({ title: errorText(err), state: 'fail' }),
  )

const resumeNow = (act: NeedsAct, reload: () => void) =>
  send('POST', act.path as `/v1/${string}`, act.body ?? {}).then(
    () => {
      toast({ title: 'The session resumes.', state: 'pass' })
      reload()
    },
    (err) => toast({ title: errorText(err), state: 'fail' }),
  )

// The entry that shows the terminal. Orca can show it only to a browser on the machine of the folder.
function reveal(t: Tree): MenuItem[] {
  const card = t.lines.find((l) => l.workspace)?.workspace
  if (!session.value?.local || session.value.machine !== t.machine) return []
  if (!card && !(t.key && t.session)) return []
  const args = card ? { card } : { key: t.key }
  return [{ label: 'Open in Orca', icon: 'eye', run: () => void run('session.reveal', args) }]
}

function menu({ tree: t, resume, busy, remove, reload }: RowProps): MenuItem[] {
  const page = sessionPage(t)
  const items: MenuItem[] = []
  if (page) items.push({ label: 'Open session', icon: 'term', run: () => navigate(page) })
  if (t.key) items.push({ label: 'Changes', icon: 'branch', run: () => navigate(`item/${t.key}/changes`) })
  items.push({ label: 'Copy the path', icon: 'copy', run: () => void copyPath(t.path) })
  if (!canWrite.value) return items
  items.push(...reveal(t))
  if (resume) items.push({ label: 'Resume now', icon: 'clock', run: () => void resumeNow(resume, reload) })
  const off = removal(t)
  if (off)
    items.push('separator', {
      label: 'Remove',
      icon: 'x',
      risk: true,
      disabled: busy,
      run: () => remove(off),
    })
  return items
}

function TreeRow(props: RowProps) {
  const { tree: t, resume, ask, reload } = props
  const id = `${t.machine}:${t.path}`
  const items = menu(props)
  const to = sessionPage(t) || (t.key && `item/${t.key}`)
  const why = t.state === 'unsafe' ? t.lines.filter((l) => !l.safe || !l.removable) : []
  const meta = [repoName(t), t.branch || 'no branch'].filter(Boolean).join(' · ')
  return (
    <li class="row tall">
      <div class="two">
        <div class="title">
          {to ? (
            <Link to={to} class="lk" data-fid={id}>
              {t.name}
            </Link>
          ) : (
            <button type="button" class="lk" data-fid={id} onClick={(e) => openMenu(e.currentTarget, items)}>
              {t.name}
            </button>
          )}
        </div>
        <div class="s m">{meta}</div>
        {why.length > 0 && <div class="s m">{why.map((l) => l.detail).join(' ')}</div>}
        {t.state === 'unlinked' && t.guess && <div class="s m">{guessText(t)}</div>}
      </div>
      <span class="k">{t.key}</span>
      <span class="cell s m">{t.session && <Tag>{resume ? 'Limited' : 'Live'}</Tag>}</span>
      <span class="cell s m">{changes(t)}</span>
      <span class="cell s m">
        <span class="fact">{t.machine}</span>
      </span>
      <span class="act">
        {canWrite.value && t.state === 'unlinked' && <LinkButtons tree={t} ask={ask} reload={reload} />}
        <Menu trigger={<IconButton small icon="more" label={`Actions of ${t.name}`} />} items={items} />
      </span>
    </li>
  )
}

function LinkButtons({ tree: t, ask, reload }: Pick<RowProps, 'tree' | 'ask' | 'reload'>) {
  const guess = t.guess?.key
  return (
    <>
      {guess && (
        <Button
          small
          icon="link"
          onClick={() => void bind(t, guess).then(reload)}
          aria-label={`Link ${t.name} to ${guess}`}
        >
          Link to {guess}
        </Button>
      )}
      <Button small kind="ghost" onClick={() => ask('link')} aria-label={`Link ${t.name} to an item`}>
        Link…
      </Button>
      <Button small kind="ghost" onClick={() => ask('make')} aria-label={`Make an item for ${t.name}`}>
        Make item
      </Button>
    </>
  )
}

type DialogProps = { tree: Tree; onClose(): void; done(): void }

function LinkDialog({ tree, onClose, done }: DialogProps) {
  const [text, setText] = useState('')
  const key = itemKey(text)
  return (
    <Dialog title={`Link ${tree.name}`} onClose={onClose}>
      <form
        class="start-form"
        onSubmit={(e) => {
          e.preventDefault()
          if (!key) return
          void bind(tree, key).then((ok) => {
            if (!ok) return
            onClose()
            done()
          })
        }}
      >
        <Field label="Item key" hint="For example OVERSIRE-12.">
          <TextInput value={text} onInput={(e) => setText(e.currentTarget.value)} />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!key}>
            Link
          </Button>
        </div>
      </form>
    </Dialog>
  )
}

function MakeDialog({ tree, onClose, done }: DialogProps) {
  const options = useOptions()
  const [project, setProject] = useState('')
  const [title, setTitle] = useState(tree.branch)
  const projects = options.data.value?.projects ?? []
  const chosen = project || projects[0]?.key

  const make = async () => {
    const r = await act('item.create', { project: chosen, title: title.trim() })
    toast({ title: r.summary, state: r.status === 'ok' ? 'pass' : 'fail' })
    if (r.status !== 'ok') return
    await bind(tree, (r.data as { key: string }).key)
    onClose()
    done()
  }

  return (
    <Dialog title={`Make an item for ${tree.name}`} onClose={onClose}>
      <form
        class="start-form"
        onSubmit={(e) => {
          e.preventDefault()
          if (chosen && title.trim())
            void make().catch((err) => toast({ title: errorText(err), state: 'fail' }))
        }}
      >
        <Field label="Project">
          <Select
            value={chosen ?? ''}
            options={projects.map((p) => ({ value: p.key, label: `${p.key} · ${p.name}` }))}
            onChange={(e) => setProject(e.currentTarget.value)}
          />
        </Field>
        <Field label="Title">
          <TextInput value={title} onInput={(e) => setTitle(e.currentTarget.value)} />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={!chosen || !title.trim()}>
            Make item
          </Button>
        </div>
      </form>
    </Dialog>
  )
}
