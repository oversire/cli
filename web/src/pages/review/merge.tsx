// The merge dialog. The daemon of the review merges. The page sends a merge only on a click.
import type { Ref } from 'preact'
import { useState } from 'preact/hooks'
import { errorText } from '../../api/client'
import type { MergeResult, ReviewDetail } from '../../api/wire/review'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Checkbox } from '../../ui/Checkbox'
import { Dialog } from '../../ui/Dialog'
import { Status } from '../../ui/Status'
import { toast } from '../../ui/toast'
import type { ReviewClient } from './api'
import {
  canSetDone,
  conflictKey,
  count,
  lostAnswer,
  type MergeRow,
  mergeRequest,
  mergeRows,
  pendingComments,
  pushCommand,
  resultLines,
} from './model'
import { copyText, useDialogFocus } from './parts'

export async function requestFix(client: ReviewClient, key: string): Promise<void> {
  try {
    const round = await client.fix(key)
    if (round.error) toast({ title: 'No agent got the conflict', body: round.error, state: 'fail' })
    else toast({ title: 'An agent fixes the conflict', state: 'pass' })
  } catch (err) {
    toast({ title: 'No agent got the conflict', body: errorText(err), state: 'fail' })
  }
}

const LOST =
  'The answer did not arrive. The page reads the review again. Look at the state before you merge again.'

type ResultProps = {
  result: MergeResult
  reviewKey: string
  client: ReviewClient
  foot: Ref<HTMLDivElement>
  onClose(): void
}

function Result({ result, reviewKey, client, foot, onClose }: ResultProps) {
  const clash = conflictKey(result, reviewKey)
  return (
    <>
      <Status state={result.merged ? 'pass' : 'fail'}>{result.merged ? 'Merged' : 'Not merged'}</Status>
      <ul class="rv-targets">
        {resultLines(result).map((line) => (
          <li key={line}>{line}</li>
        ))}
      </ul>
      {result.removed && <p>The worktree group is removed.</p>}
      {result.error && <p>{result.error}</p>}
      {result.trackerError && <p>The tracker: {result.trackerError}</p>}
      {result.notPushed.map((n) => (
        <p key={`${n.root}/${n.repo}`} class="f rv-wrap">
          <span>
            Not pushed: {n.repo} has {count(n.ahead, 'commit')} on {n.base}.
          </span>
          <Button small onClick={() => void copyText(pushCommand(n), 'The push command is copied')}>
            Copy the push command
          </Button>
        </p>
      ))}
      <div class="f end" ref={foot}>
        {clash && (
          <Button
            onClick={() => {
              onClose()
              void requestFix(client, clash)
            }}
          >
            Ask an agent to fix it
          </Button>
        )}
        <Button kind="main" onClick={onClose}>
          Close
        </Button>
      </div>
    </>
  )
}

type PartsProps = {
  rows: MergeRow[]
  folded: boolean
  picked: string[]
  toggle(key: string, on: boolean): void
}

function Parts({ rows, folded, picked, toggle }: PartsProps) {
  return (
    <ul class="rv-targets">
      {rows.map((row) => (
        <li key={row.key}>
          {folded && (
            <span class="f rv-wrap">
              <Checkbox
                label={row.key}
                checked={picked.includes(row.key)}
                disabled={row.reason !== undefined}
                onChange={(on) => toggle(row.key, on)}
              />
              {row.reason && <span class="s m">{row.reason}</span>}
            </span>
          )}
          {!row.merged && row.lines.map((line) => <p key={line}>{line}</p>)}
          {!folded && row.reason && <p class="s m">Now: {row.reason}.</p>}
        </li>
      ))}
    </ul>
  )
}

type Props = {
  detail: ReviewDetail
  client: ReviewClient
  machine: string
  onClose(): void
}

export function MergeDialog({ detail, client, machine, onClose }: Props) {
  const { key, parts, state } = detail.summary
  const rows = mergeRows(detail)
  const [skipped, setSkipped] = useState<string[]>([])
  const [removeGroup, setRemoveGroup] = useState(true)
  const [setDone, setSetDone] = useState(true)
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState<MergeResult>()
  const [error, setError] = useState('')
  const foot = useDialogFocus(result ?? error)
  // A review of one part has no choice: the daemon tells why it cannot merge.
  const picked = parts ? rows.filter((r) => !r.reason && !skipped.includes(r.key)).map((r) => r.key) : [key]
  const done = canSetDone(rows, picked)
  const notes = pendingComments(detail.comments).length
  const close = () => {
    if (!busy) onClose()
  }

  const merge = async () => {
    setBusy(true)
    setError('')
    announce('Merging')
    try {
      const res = await client.merge(key, mergeRequest(rows, picked, removeGroup, setDone))
      setResult(res)
      announce(res.merged ? 'Merged' : 'Not merged')
    } catch (err) {
      const text = lostAnswer(err) ? LOST : errorText(err)
      setError(text)
      announce(text)
    }
    setBusy(false)
  }

  return (
    <Dialog title={`Merge ${key}`} onClose={close} width={520}>
      {result && <Result result={result} reviewKey={key} client={client} foot={foot} onClose={onClose} />}
      {!result && state === 'merged' && <p>This review is merged.</p>}
      {!result && state !== 'merged' && (
        <>
          <Parts
            rows={rows}
            folded={parts !== undefined}
            picked={picked}
            toggle={(k, on) => setSkipped(on ? skipped.filter((x) => x !== k) : [...skipped, k])}
          />
          <Checkbox label="Remove the worktree group" checked={removeGroup} onChange={setRemoveGroup} />
          <Checkbox
            label={`Set ${key} to Done with a merge comment`}
            checked={setDone && done}
            disabled={!done}
            onChange={setSetDone}
          />
          {notes > 0 && (
            <p class="rv-msg">
              <Status state="warn">{`${count(notes, 'note')} not sent. The agent never sees them.`}</Status>
            </p>
          )}
          <p class="s m">The daemon on {machine} merges. Nothing is pushed. There is no undo.</p>
        </>
      )}
      {error && (
        <p class="rv-msg" role="alert">
          <Status state="fail">{error}</Status>
        </p>
      )}
      {!result && (
        <div class="f end" ref={foot}>
          <Button kind="ghost" disabled={busy} onClick={close}>
            Cancel
          </Button>
          {state !== 'merged' && (
            <Button kind="main" disabled={busy || picked.length === 0} onClick={() => void merge()}>
              {busy ? 'Merging' : 'Merge'}
            </Button>
          )}
        </div>
      )}
    </Dialog>
  )
}
