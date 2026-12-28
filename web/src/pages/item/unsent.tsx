// The changes that the tracker does not have yet: the boxes of the head, and the mark of a field.
import { useEffect, useState } from 'preact/hooks'
import type { ItemView, Unsent } from '../../api/wire/work'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { useKeptFocus } from '../../ui/roving'
import { Status } from '../../ui/Status'
import { UnsentMark } from '../work-kit/UnsentMark'
import { run, writable } from './data'
import {
  refusedLine,
  refusedTitle,
  type UnsentField,
  unsentAt,
  unsentNews,
  waitingLine,
  waitingTitle,
} from './model'

type MarkProps = { item: ItemView; field: UnsentField; class?: string }

export function FieldMark({ item, field, class: more }: MarkProps) {
  const tracker = unsentAt(item.unsent, field)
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

// What the live region last knew of each item. A tab of the item makes the head again.
const told = new Map<string, Unsent | undefined>()

export function UnsentBoxes({ item, changed }: { item: ItemView; changed(): void }) {
  const { key, unsent } = item
  const now = useNow(unsent?.nextTry)
  // The focus stays on a button, or goes to the next box or the title, when a box goes.
  const kept = useKeptFocus<HTMLDivElement>('.note', 'button')
  useEffect(() => {
    const news = unsentNews(told.get(key), unsent)
    told.set(key, unsent)
    if (news) announce(news)
  }, [key, unsent])
  const may = writable(item)
  return (
    <div class="it-unsent" {...kept}>
      {!!unsent?.count && (
        <div key="waits" class="note">
          <div class="open-why f wrap">
            <Status state="queue">{waitingTitle(unsent)}</Status>
            <span class="s m">{waitingLine(unsent, now)}</span>
          </div>
          {may && (
            <Button small onClick={() => void run('item.sendChanges', { key }, changed)}>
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
          {may && (
            <>
              <Button small onClick={() => void run('item.sendChanges', { key, change: r.id }, changed)}>
                Try again
              </Button>
              <Button
                small
                kind="ghost"
                onClick={() => void run('item.dropChange', { key, change: r.id }, changed)}
              >
                Drop the change
              </Button>
            </>
          )}
        </div>
      ))}
    </div>
  )
}
