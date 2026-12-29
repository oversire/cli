import { useEffect } from 'preact/hooks'
import { canWrite } from '../../api/session'
import type { NeedsList, NeedsRow } from '../../api/wire/work'
import { registry } from '../../shell/registry'
import { Button } from '../../ui/Button'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Pane } from '../../ui/Pane'
import { delayed, needsNow, questions } from './data'
import { headline, waiting } from './model'
import { Needs } from './Needs'
import { Agents, Digest, Moving, Ready, Tests } from './Now'
import { Questions } from './Questions'
import './home.css'

// The agents that work now, and the newest CI failure.
function Answer({ needs }: { needs: NeedsList }) {
  const n = needs.working
  const failed = needs.rows
    .filter((r) => r.kind === 'runFailed')
    .reduce<NeedsRow | undefined>((last, r) => (last && last.at > r.at ? last : r), undefined)
  const text = failed && `${failed.key}: ${failed.reason}`
  return (
    <>
      {n === 0 ? 'No agent works now.' : n === 1 ? 'One agent works now.' : `${n} agents work now.`}{' '}
      {failed &&
        (/^https?:/.test(failed.page) ? (
          <a href={failed.page} target="_blank" rel="noopener">
            {text}
          </a>
        ) : (
          <Link to={failed.page}>{text}</Link>
        ))}
    </>
  )
}

export function Home() {
  useEffect(() => needsNow.use(), [])
  useEffect(() => questions.use(), [])
  const needs = needsNow.data.value
  const list = questions.data.value?.questions ?? []
  const session = registry().commands.find((c) => c.id === 'session.new')
  const title = needs ? headline(waiting(needs, list, delayed.held.value)) : 'Home'
  return (
    <div class="pg fix">
      <PageHead
        title={title}
        answer={needs && <Answer needs={needs} />}
        actions={
          session &&
          canWrite.value && (
            <Button kind="main" onClick={session.run}>
              New session
            </Button>
          )
        }
      />
      <Pane>
        {/* A failed read shows its text. With no questions, the section does not show. */}
        {questions.error.value ? (
          <Loaded of={questions}>{() => <Questions list={list} rows={needs?.rows ?? []} />}</Loaded>
        ) : (
          <Questions list={list} rows={needs?.rows ?? []} />
        )}
        <Loaded of={needsNow}>{(d) => <Needs needs={d} asked={new Set(list.map((q) => q.id))} />}</Loaded>
        <Digest />
        <Agents />
        <Moving />
        <Tests />
        <Ready />
      </Pane>
    </div>
  )
}
