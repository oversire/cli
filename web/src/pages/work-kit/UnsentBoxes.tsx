// The changes that the tracker does not have yet: the boxes of a page head, and the marks.
import { useEffect, useState } from 'preact/hooks'
import type { Unsent } from '../../api/wire/work'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { useKeptFocus } from '../../ui/roving'
import { Status } from '../../ui/Status'
import {
  refusedLine,
  refusedTitle,
  type UnsentField,
  unsentAt,
  unsentNews,
  waitingLine,
  waitingTitle,
} from './unsent'
import './work-kit.css'

// The mark of a value that the tracker does not have yet.
export function UnsentMark({ tracker, class: more }: { tracker: string; class?: string }) {
  return (
    <Status state="queue" class={more ? `s open-mark ${more}` : 's open-mark'}>
      Not in {tracker} yet
    </Status>
  )
}

type MarkProps = { unsent: Unsent | undefined; field: UnsentField; class?: string }

export function FieldMark({ unsent, field, class: more }: MarkProps) {
  const tracker = unsentAt(unsent, field)
  return tracker ? <UnsentMark tracker={tracker} {...(more ? { class: more } : {})} /> : null
}

// The time now. It moves each second until the given time.
function useNow(until: string | undefined): Date {
  const [, setTick] = useState(0)
  useEffect(() => {
    if (!until || Date.parse(until) <= Date.now()) return
    const timer = setInterval(() => {
      setTick((n) => n + 1)
      if (Date.parse(until) <= Date.now()) clearInterval(timer)
    }, 1000)
    return () => clearInterval(timer)
  }, [until])
  return new Date()
}

// What the live region last knew of each item and epic. A tab of the page makes the head again.
const told = new Map<string, Unsent | undefined>()

type BoxProps = {
  unsent: Unsent | undefined
  of: { key: string } | { project: string; epic: string }
  act?: (id: string, args: object) => unknown // none: the page takes no write
}

export function UnsentBoxes({ unsent, of, act }: BoxProps) {
  const id = JSON.stringify(of)
  const now = useNow(unsent?.nextTry)
  // The focus stays on a button, or goes to the next box or the title, when a box goes.
  const kept = useKeptFocus<HTMLDivElement>('.note', 'button')
  useEffect(() => {
    const news = unsentNews(told.get(id), unsent)
    told.set(id, unsent)
    if (news) announce(news)
  }, [id, unsent])
  return (
    <div class="unsent" {...kept}>
      {!!unsent?.count && (
        <div key="waits" class="note">
          <div class="open-why f wrap">
            <Status state="queue">{waitingTitle(unsent)}</Status>
            <span class="s m">{waitingLine(unsent, now)}</span>
          </div>
          {act && (
            <Button small onClick={() => act('item.sendChanges', of)}>
              Send now
            </Button>
          )}
        </div>
      )}
      {unsent?.refused?.map((r) => (
        <div key={r.id} class="note">
          <div class="open-why">
            <Status state="fail">{refusedTitle(unsent.tracker)}</Status>
            <p>{refusedLine(r)}</p>
            <p class="s m">
              {unsent.tracker} says: “{r.reason}”
            </p>
          </div>
          {act && (
            <>
              <Button small onClick={() => act('item.sendChanges', { ...of, change: r.id })}>
                Try again
              </Button>
              <Button small kind="ghost" onClick={() => act('item.dropChange', { ...of, change: r.id })}>
                Drop the change
              </Button>
            </>
          )}
        </div>
      ))}
    </div>
  )
}
