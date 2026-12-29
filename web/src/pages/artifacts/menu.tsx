import { useState } from 'preact/hooks'
import { errorText, get, send } from '../../api/client'
import { useResource } from '../../api/resource'
import { canWrite, session } from '../../api/session'
import type { AgentAccountView } from '../../api/wire/agent-account'
import type { AppCallResult } from '../../api/wire/app-call'
import type {
  ArtifactAnswer,
  ArtifactDetail,
  ArtifactMoveResult,
  ArtifactRow,
  ArtifactSessionPage,
  ArtifactSessionSet,
  ArtifactShare,
  ArtifactSharesPage,
} from '../../api/wire/artifact'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { IconButton } from '../../ui/IconButton'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { copy } from '../../ui/LogView'
import { Menu, type MenuItem } from '../../ui/Menu'
import { Options } from '../../ui/Options'
import { toast } from '../../ui/toast'
import { ago, copyTarget, openRow, targetTitle, type Viewer } from './state'

export type Panel = 'versions' | 'move' | 'link' | 'shares'

// What one row does. A call for an artifact of a member names the member, and the home passes it on.
class RowActions {
  readonly here = session.value?.machine
  readonly query: { machine: string | undefined }
  private readonly path: `/v1/artifacts/${string}`
  readonly label: string

  constructor(
    readonly row: ArtifactRow,
    private readonly reload: () => Promise<void>,
  ) {
    this.query = { machine: row.machine === this.here ? undefined : row.machine }
    this.path = `/v1/artifacts/${encodeURIComponent(row.id)}`
    this.label = row.title || row.name
  }

  get<T>(part: '' | '/session' | '/shares', signal: AbortSignal): Promise<T> {
    return get<T>(`${this.path}${part}`, { query: this.query, signal })
  }

  // One write, then the rows again. A failure shows as a notice.
  async write(failed: string, call: () => Promise<void>): Promise<void> {
    try {
      await call()
    } catch (err) {
      toast({ title: failed, body: errorText(err), state: 'fail' })
    }
    await this.reload()
  }

  private post<T>(part: string, body?: unknown): Promise<T> {
    return send<T>('POST', `${this.path}${part}`, body, { query: this.query })
  }

  open(to: Viewer): void {
    if ('off' in to) toast({ title: to.off, state: 'warn' })
    else window.open(to.href, '_blank', 'noopener')
  }

  // The browser can refuse a copy after a call. The notice then has a button that copies.
  async copy(text: string, done: string): Promise<void> {
    try {
      await copy(text)
      toast({ title: done, state: 'pass' })
    } catch {
      const again = { label: 'Copy', run: () => void this.copy(text, done) }
      toast({ title: 'The text is not copied', body: text, state: 'warn', actions: [again] })
    }
  }

  copyPath(): void {
    const { machine, path } = this.row
    void this.copy(machine === this.here ? `${path}` : `${machine}:${path}`, 'The bundle path is copied')
  }

  copyTailnetLink(): Promise<void> {
    return this.write('No tailnet link', async () => {
      const share = await this.post<ArtifactShare>('/shares', { scope: 'tailnet', reuse: true })
      await this.copy(share.url, 'The tailnet link is copied')
    })
  }

  publish(): Promise<void> {
    return this.write('Not published', async () => {
      const a = await this.post<ArtifactAnswer>('/publish')
      const reason = a.next.reason
      if (a.next.next === 'waiting')
        toast({
          title: `Waiting for ${targetTitle(a.artifact.target)} · v${a.version}`,
          body: reason ?? '',
          state: 'wait',
        })
      else if (a.next.next === 'refused')
        toast({ title: 'Not published', body: reason ?? 'The target refused it.', state: 'stop' })
      else toast({ title: `Published · v${a.version}`, state: 'pass' })
    })
  }

  move(to: string): Promise<void> {
    return this.write('Not moved', async () => {
      const body = { id: this.row.id, to }
      const r = await send<ArtifactMoveResult>('POST', '/v1/artifacts/move', body, { query: this.query })
      const kept = r.kept[0]
      if (kept)
        toast({
          title: `Kept on ${targetTitle(this.row.target)}`,
          body: kept.next.reason ?? kept.next.next,
          state: 'warn',
        })
      else toast({ title: `Moved to ${targetTitle(to)}`, state: 'pass' })
    })
  }

  link(change: ArtifactSessionSet): Promise<void> {
    return this.write('The link did not change', async () => {
      await this.post('/session', change)
    })
  }

  revoke(share: string): Promise<void> {
    return this.write('The link stays', async () => {
      await this.post(`/shares/${encodeURIComponent(share)}/revoke`)
      toast({ title: 'The link is revoked', state: 'pass' })
    })
  }

  // A person shares the page in claude.ai, then confirms it here.
  async share(to: Viewer): Promise<void> {
    this.open(to)
    const yes = await ask({
      title: `Did you share ${this.label} with the org in claude.ai?`,
      body: 'Yes marks the copy as shared.',
      yes: 'Yes, it is shared',
    })
    if (!yes) return
    await this.write('Not marked as shared', async () => {
      await this.post('/shared')
    })
  }

  // The menu of the row. A "Read and answer" browser gets only the reads.
  menu(write: boolean, show: (panel: Panel) => void): MenuItem[] {
    const { row } = this
    const to = copyTarget(row, this.here)
    const waits = row.copy?.private && row.copy.state === 'published' && row.copy.target.startsWith('claude:')
    const items: (MenuItem | false | undefined)[] = [
      to && { label: 'Open the copy on its target', icon: 'right', run: () => this.open(to) },
      { label: 'Show versions', icon: 'clock', run: () => show('versions') },
      write && 'separator',
      write && { label: 'Move to…', icon: 'up', run: () => show('move') },
      write && row.latest > 0 && { label: 'Publish again', icon: 'runs', run: () => void this.publish() },
      write && waits && to && { label: 'Share on Claude…', icon: 'eye', run: () => void this.share(to) },
      write && { label: 'Link a session…', icon: 'term', run: () => show('link') },
      write &&
        row.session !== undefined &&
        row.session.state !== 'none' && {
          label: 'Unlink the session',
          icon: 'x',
          run: () => void this.link({ clear: true }),
        },
      'separator',
      { label: 'Copy link', icon: 'link', run: () => void this.copy(row.local, 'The link is copied') },
      write &&
        row.latest > 0 && {
          label: 'Copy tailnet link',
          icon: 'link',
          run: () => void this.copyTailnetLink(),
        },
      write && { label: 'Revoke a link…', icon: 'stop', run: () => show('shares') },
      row.path !== undefined && { label: 'Copy the bundle path', icon: 'copy', run: () => this.copyPath() },
    ]
    return items.filter((i): i is MenuItem => Boolean(i))
  }
}

type PanelProps = { of: RowActions; close(): void }

function Versions({ of, close }: PanelProps) {
  const r = useResource(
    `artifact:${of.row.machine}:${of.row.id}`,
    (signal) => of.get<ArtifactDetail>('', signal),
    ['kind/artifact.*', 'state/artifacts'],
  )
  return (
    <Dialog title={`Versions of ${of.label}`} onClose={close}>
      <Loaded of={r} empty={(d) => (d.versions.length ? undefined : 'No version yet.')}>
        {(d) => (
          <ul class="art-list">
            {d.versions.map((v) => {
              const to = openRow(of.row, of.here, v.n)
              const text = `v${v.n}${v.label ? ` · ${v.label}` : ''}`
              return (
                <li key={v.n}>
                  {'off' in to ? (
                    <span>
                      {text} · {to.off}
                    </span>
                  ) : 'to' in to ? (
                    <Link to={to.to} onClick={close}>
                      {text}
                    </Link>
                  ) : (
                    <a href={to.href}>{text}</a>
                  )}
                  <span class="s m">
                    {ago(Date.parse(v.at), Date.now())} · {v.by} ·{' '}
                    {v.files === 1 ? '1 file' : `${v.files} files`}
                  </span>
                </li>
              )
            })}
          </ul>
        )}
      </Loaded>
    </Dialog>
  )
}

// The footer of a dialog that picks one value.
function Pick({
  close,
  label,
  run,
}: {
  close(): void
  label: string
  run: (() => Promise<void>) | undefined
}) {
  return (
    <div class="f end">
      <Button kind="ghost" onClick={close}>
        Cancel
      </Button>
      <Button
        kind="main"
        disabled={!run}
        onClick={() => {
          close()
          void run?.()
        }}
      >
        {label}
      </Button>
    </div>
  )
}

// This Mac and each Claude account. The account that the artifact is on now is not a choice.
function Move({ of, close }: PanelProps) {
  const [to, setTo] = useState('')
  const r = useResource(
    'artifact-accounts',
    async (signal) => {
      const answer = await get<AppCallResult>('/v1/actions/account.list', { signal })
      return (answer.data as AgentAccountView[]).map((a) => a.def).filter((d) => d.harness === 'claude')
    },
    ['state/store'],
  )
  return (
    <Dialog title={`Move ${of.label} to`} onClose={close}>
      <p class="m">
        The copy on {targetTitle(of.row.target)} goes away when the move works. The files stay on{' '}
        {of.row.machine}.
      </p>
      <Loaded of={r}>
        {(accounts) => (
          <Options
            label="Target"
            value={to}
            onChange={setTo}
            options={[
              { value: 'mac', label: 'This Mac' },
              ...accounts.map((a) => ({
                value: a.id,
                label: a.label ? `Claude · ${a.label}` : targetTitle(a.id),
              })),
            ].filter((o) => o.value !== of.row.target)}
          />
        )}
      </Loaded>
      <Pick close={close} label="Move" run={to ? () => of.move(to) : undefined} />
    </Dialog>
  )
}

function LinkSession({ of, close }: PanelProps) {
  const [id, setId] = useState('')
  const r = useResource(
    `artifact-session:${of.row.machine}:${of.row.id}`,
    (signal) => of.get<ArtifactSessionPage>('/session', signal),
    ['kind/artifact.*', 'state/artifacts'],
  )
  return (
    <Dialog title={`Link ${of.label} to a session`} onClose={close}>
      <Loaded of={r} empty={(page) => (page.sessions.length ? undefined : 'No session runs now.')}>
        {(page) => (
          <Options
            label="Session"
            value={id}
            onChange={setId}
            options={page.sessions.map((s) => ({
              value: s.id,
              label: [s.harness, s.title].filter(Boolean).join(' · ') || s.id,
              hint: s.folder ?? '',
            }))}
          />
        )}
      </Loaded>
      <Pick close={close} label="Link" run={id ? () => of.link({ session: id }) : undefined} />
    </Dialog>
  )
}

function Shares({ of, close }: PanelProps) {
  const r = useResource(
    `artifact-shares:${of.row.machine}:${of.row.id}`,
    (signal) => of.get<ArtifactSharesPage>('/shares', signal),
    ['kind/artifact.*', 'state/artifacts'],
  )
  const active = (page: ArtifactSharesPage) => page.shares.filter((s) => !s.revokedAt)
  return (
    <Dialog title={`Share links of ${of.label}`} onClose={close}>
      <Loaded of={r} empty={(page) => (active(page).length ? undefined : 'No link is active.')}>
        {(page) => (
          <ul class="art-list">
            {active(page).map((s) => (
              <li key={s.id}>
                <span class="art-url">{s.url}</span>
                <span class="s m">
                  {s.version ? `v${s.version}` : 'the latest version'} · made{' '}
                  {ago(Date.parse(s.createdAt), Date.now())}
                </span>
                <Button small kind="risk" onClick={() => void of.revoke(s.id)}>
                  Revoke
                </Button>
              </li>
            ))}
          </ul>
        )}
      </Loaded>
      <div class="f end">
        <Button onClick={close}>Close</Button>
      </div>
    </Dialog>
  )
}

const PANELS = { versions: Versions, move: Move, link: LinkSession, shares: Shares }

type RowMenuProps = { row: ArtifactRow; reload(): Promise<void>; show(panel: Panel): void }

export function RowMenu({ row, reload, show }: RowMenuProps) {
  const of = new RowActions(row, reload)
  return (
    <span class="act h">
      <Menu
        trigger={<IconButton small icon="more" label={`Actions for ${of.label}`} />}
        items={of.menu(canWrite.value, show)}
      />
    </span>
  )
}

// The dialog of a menu item. It is not in the row, so a right click in it does not open the row menu.
export function RowPanel({
  row,
  reload,
  panel,
  close,
}: Omit<RowMenuProps, 'show'> & { panel: Panel; close(): void }) {
  const Shown = PANELS[panel]
  return <Shown of={new RowActions(row, reload)} close={close} />
}
