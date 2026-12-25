// The list of the runbooks. "?book=<id>" opens the editor of one, "?book=new" a new one.
import { useResource } from '../../../api/resource'
import { canWrite } from '../../../api/session'
import type { RouteProps } from '../../../shell/registry'
import { Button } from '../../../ui/Button'
import { LinkButton } from '../../../ui/LinkButton'
import { Loaded } from '../../../ui/Loaded'
import { Section } from '../../../ui/Section'
import { SettingsBody, useSettings } from '../frame/useSettings'
import { act, read } from './api'
import { BookEditor } from './BookEditor'
import { Line, Lines } from './Line'
import { Areas, Cleanup, ProjectQueues, QueueRules } from './Queue'

export type BookRow = { id: string; name: string; steps: string[]; defaultOf: string[] }

export const useBooks = () =>
  useResource('runbooks:list', (signal) => read<BookRow[]>('runbook.list', {}, signal), [
    'state/store',
    'state/feed',
  ])

export function Runbooks({ query }: RouteProps) {
  // A member daemon has no runbooks: the section read gives the link to the home.
  const { book } = useSettings('projects')
  const id = query.get('book')
  return (
    <SettingsBody of={book} page="runbooks">
      {() =>
        id ? (
          <BookEditor key={id} id={id} />
        ) : (
          <>
            <Books />
            <ProjectQueues />
            <QueueRules />
            <Cleanup />
            <Areas />
          </>
        )
      }
    </SettingsBody>
  )
}

function Books() {
  const books = useBooks()
  const undo = async () => {
    await act('runbook.undo', {})
    await books.reload()
  }
  return (
    <Section
      title="Runbooks"
      end={
        canWrite.value && (
          <>
            <Button small kind="ghost" onClick={() => void undo()}>
              Undo the last change
            </Button>
            <LinkButton small icon="plus" to="settings/runbooks?book=new">
              New runbook
            </LinkButton>
          </>
        )
      }
    >
      <Loaded of={books} empty={(rows) => (rows.length ? undefined : 'There are no runbooks.')}>
        {(rows) => (
          <Lines label="Runbooks">
            {rows.map((b) => (
              <Line
                key={b.id}
                title={b.name}
                sub={`${b.steps.join(' → ')} · ${b.defaultOf.length ? `ships ${b.defaultOf.join(', ')}` : 'no project ships with it'}`}
              >
                <span class="s m">{b.steps.length === 1 ? '1 step' : `${b.steps.length} steps`}</span>
                <LinkButton
                  small
                  to={`settings/runbooks?book=${encodeURIComponent(b.id)}`}
                  data-fid={`book:${b.id}`}
                  aria-label={`${canWrite.value ? 'Edit' : 'Show'} ${b.name}`}
                >
                  {canWrite.value ? 'Edit' : 'Show'}
                </LinkButton>
              </Line>
            ))}
          </Lines>
        )}
      </Loaded>
    </Section>
  )
}
