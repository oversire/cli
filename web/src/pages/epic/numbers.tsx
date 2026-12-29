// The tab "Timeline" of an epic.
import { useState } from 'preact/hooks'
import type { Event } from '../../api/wire/event'
import { Button } from '../../ui/Button'
import { Link } from '../../ui/Link'
import { Loaded } from '../../ui/Loaded'
import { withEpic } from './body'
import { useEvents } from './data'
import { day } from './model'

const STEP = 100

function TimelineRow({ row }: { row: Event }) {
  const at = new Date(row.at)
  return (
    <li>
      <time class="s m" dateTime={row.at}>
        {day(row.at)} {at.toTimeString().slice(0, 5)}
      </time>
      <span class="grow">
        {row.summary || row.kind}
        <span class="s m"> · {row.actor}</span>
      </span>
      {row.item?.includes('-') && !row.item.includes(':') && (
        <Link class="k" to={`item/${row.item}`}>
          {row.item}
        </Link>
      )}
    </li>
  )
}

export const Timeline = withEpic(function TimelineBody({ view }) {
  const events = useEvents(view, '')
  const [shown, setShown] = useState(STEP)
  return (
    <Loaded of={events} empty={(rows) => (rows.length ? undefined : 'No events.')}>
      {(rows) => (
        <>
          <ol class="epic-timeline" aria-label="Timeline, newest first">
            {rows
              .slice(-shown)
              .reverse()
              .map((row) => (
                <TimelineRow key={row.seq} row={row} />
              ))}
          </ol>
          {rows.length > shown && <Button onClick={() => setShown(shown + STEP)}>Show older events</Button>}
        </>
      )}
    </Loaded>
  )
})
