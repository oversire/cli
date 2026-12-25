// The writes of a pull request and their dialogs. Only a click starts a write.
import { signal } from '@preact/signals'
import type { ComponentChildren } from 'preact'
import { useEffect, useState } from 'preact/hooks'
import { errorText } from '../../api/client'
import { reloadLive } from '../../api/resource'
import type { CIRunView, PullRow } from '../../api/wire/ci'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Dialog } from '../../ui/Dialog'
import { Field } from '../../ui/Field'
import { Segmented } from '../../ui/Segmented'
import { Status } from '../../ui/Status'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { act, write } from '../runs/actions'
import { fixCI } from '../runs/dialogs'

type Kind = 'pr.merge' | 'pr.requestChanges' | 'pr.comment' | 'item.link'

const shown = signal<{ kind: Kind; pr: PullRow } | undefined>(undefined)

export const show = (kind: Kind, pr: PullRow) => {
  shown.value = { kind, pr }
}

function close(): void {
  shown.value = undefined
}

const target = (pr: PullRow) => ({ repo: pr.repo, number: pr.number })

export const approve = (pr: PullRow) =>
  write(`#${pr.number} is not approved`, () => act('pr.approve', target(pr)))

export async function closePull(pr: PullRow): Promise<void> {
  const body = `${pr.title}. GitHub closes it with no merge.`
  if (!(await ask({ title: `Close #${pr.number}?`, body, yes: 'Close the pull request', risk: true }))) return
  await write(`#${pr.number} did not close`, () => act('pr.close', target(pr)))
}

export async function deleteBranch(pr: PullRow): Promise<void> {
  const body = `GitHub deletes the branch ${pr.head} of ${pr.repo}.`
  if (!(await ask({ title: 'Delete the branch?', body, yes: 'Delete the branch', risk: true }))) return
  await write('The branch is not deleted', () => act('pr.deleteBranch', target(pr)))
}

// The fix dialog of the Runs pages, with the item of the pull request.
export const fix = (pr: PullRow, run: CIRunView) => void fixCI(pr.item ? { ...run, item: pr.item } : run)

type SendProps = {
  title: string
  yes: string
  ready?: boolean
  run(): Promise<string>
  children: ComponentChildren
}

// A dialog that stays open when the write fails, so the text of the user stays.
function Send({ title, yes, ready = true, run, children }: SendProps) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const end = () => {
    if (!busy) close()
  }
  const send = async () => {
    if (busy) return
    setBusy(true)
    setError('')
    try {
      toast({ title: await run(), state: 'pass' })
      close()
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
    await reloadLive()
  }
  return (
    <Dialog title={title} onClose={end} width={520}>
      {children}
      {error && (
        <p role="alert">
          <Status state="fail">{error}</Status>
        </p>
      )}
      <div class="f end run-foot">
        <Button kind="ghost" aria-disabled={busy} onClick={end}>
          Cancel
        </Button>
        {/* Not `disabled` while busy: the button keeps the focus when the write fails. */}
        <Button kind="main" disabled={!ready} aria-disabled={busy} onClick={() => void send()}>
          {yes}
        </Button>
      </div>
    </Dialog>
  )
}

const METHODS = [
  { value: 'squash', label: 'Squash' },
  { value: 'merge', label: 'Merge commit' },
  { value: 'rebase', label: 'Rebase' },
]

function Merge({ pr }: { pr: PullRow }) {
  const [method, setMethod] = useState('squash')
  return (
    <Send
      title={`Merge #${pr.number} on GitHub?`}
      yes="Merge"
      run={() => act('pr.merge', { ...target(pr), method })}
    >
      <p class="m">
        {pr.title}. This changes the branch {pr.base} of {pr.repo} on GitHub.
      </p>
      <Segmented label="Merge method" options={METHODS} value={method} onChange={setMethod} />
    </Send>
  )
}

function Text({ pr, kind }: { pr: PullRow; kind: 'pr.requestChanges' | 'pr.comment' }) {
  const [body, setBody] = useState('')
  const changes = kind === 'pr.requestChanges'
  return (
    <Send
      title={changes ? `Request changes on #${pr.number}` : `Comment on #${pr.number}`}
      yes={changes ? 'Request changes' : 'Comment'}
      ready={body.trim() !== ''}
      run={() => act(kind, { ...target(pr), body })}
    >
      <Field label={changes ? 'What to change' : 'Comment'} hint="Markdown.">
        <TextArea rows={8} value={body} onInput={(e) => setBody(e.currentTarget.value)} />
      </Field>
    </Send>
  )
}

function LinkItem({ pr }: { pr: PullRow }) {
  const [key, setKey] = useState('')
  return (
    <Send
      title="Link an item"
      yes="Link"
      ready={key.trim() !== ''}
      run={() => act('item.link', { key: key.trim(), url: pr.url, title: `PR #${pr.number}` })}
    >
      <Field label="Item key" hint="For example OVERSIRE-12. The item gets a link to this pull request.">
        <TextInput value={key} onInput={(e) => setKey(e.currentTarget.value)} />
      </Field>
    </Send>
  )
}

// Each pull request page has this once. A dialog goes away with its page.
export function PullDialogs() {
  useEffect(() => close, [])
  const open = shown.value
  if (!open) return null
  const { kind, pr } = open
  if (kind === 'pr.merge') return <Merge pr={pr} />
  if (kind === 'item.link') return <LinkItem pr={pr} />
  return <Text pr={pr} kind={kind} />
}
