// The sessions of all machines, in groups.
import { canWrite } from '../../api/session'
import type { MachineSessions, QuestionRow, SessionRow } from '../../api/wire/daemon'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { PageHead } from '../../ui/PageHead'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { age as short } from '../work-kit/item'
import { questionList, sessionList, useData, useNow, usePoll } from './api'
import { age, GROUPS, isOpen, markOf, openQuestion, sessionPath, who } from './model'

function marked(data: MachineSessions | undefined, questions: QuestionRow[]) {
  return (data?.sessions ?? []).map((row) => {
    const q = openQuestion(questions, row)
    return { row, q, mark: markOf(row, q !== undefined) }
  })
}

const newest = (a: { row: SessionRow }, b: { row: SessionRow }) =>
  new Date(b.row.since).getTime() - new Date(a.row.since).getTime()

export function ListPage() {
  const sessions = useData(sessionList())
  const questions = useData(questionList())
  usePoll(sessions, questions)
  const now = useNow()
  const list = marked(sessions.data.value, questions.data.value?.questions ?? []).sort(newest)
  const open = list.filter((s) => isOpen(s.mark)).length
  return (
    <div class="pg sq">
      <PageHead
        title={sessions.data.value ? `${open} open ${open === 1 ? 'session' : 'sessions'}` : 'Sessions'}
        answer="Each session runs on the machine with its worktree. Close the browser, and the agents go on."
        actions={
          canWrite.value && (
            <LinkButton to="sessions/new" icon="plus">
              New session
            </LinkButton>
          )
        }
      />
      <Loaded
        of={sessions}
        empty={(d) => (!d.sessions.length && !d.offline?.length ? 'No sessions.' : undefined)}
      >
        {(data) => (
          <>
            {GROUPS.map((group) => {
              const rows = list.filter((s) => s.mark.group === group.id)
              if (!rows.length) return null
              return (
                <Section key={group.id} title={group.title} count={rows.length}>
                  <Rows label={group.title} cols="session">
                    {rows.map(({ row, q, mark }) => (
                      <Row
                        key={`${row.machine}/${row.id}`}
                        id={`${row.machine}/${row.id}`}
                        to={sessionPath(row)}
                        title={row.title || row.id}
                        state={mark.state}
                        sub={who(row)}
                        ticket={row.key ?? ''}
                        cells={[mark.word, <span class="age fact">{short(row.since, new Date(now))}</span>]}
                        actions={
                          q && (
                            <LinkButton small kind="main" to={`needs/${encodeURIComponent(q.id)}`}>
                              Answer
                            </LinkButton>
                          )
                        }
                        showActions
                      />
                    ))}
                  </Rows>
                </Section>
              )
            })}
            {data.offline && (
              <Section title="Offline machines" count={data.offline.length}>
                <Rows label="Offline machines">
                  {data.offline.map((m) => (
                    <Row
                      key={m.machine}
                      id={m.machine}
                      to="settings/machines"
                      title={`${m.machine} is offline`}
                      state="warn"
                      sub={`Its sessions do not show.${m.lastSeen ? ` Last seen ${age(m.lastSeen, now)} ago.` : ''}`}
                    />
                  ))}
                </Rows>
              </Section>
            )}
          </>
        )}
      </Loaded>
    </div>
  )
}
