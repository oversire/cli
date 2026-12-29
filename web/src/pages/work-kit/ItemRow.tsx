import { canWrite } from '../../api/session'
import type { ItemRow as Item } from '../../api/wire/work'
import { Button } from '../../ui/Button'
import { LinkButton } from '../../ui/LinkButton'
import { openMenu } from '../../ui/Menu'
import { Row } from '../../ui/Rows'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { Tag } from '../../ui/Tag'
import { toast } from '../../ui/toast'
import { ItemMenu, io } from './ItemMenu'
import { age, type Marks, rowNotes, rowState } from './item'
import { agents } from './reads'
import { write } from './state'
import { UnsentMark } from './UnsentBoxes'
import './work-kit.css'

// Starts a session with the agent of the project, or with an agent of the menu.
async function start(anchor: HTMLElement, key: string, changed: () => void): Promise<void> {
  const run = async (agent?: string) => {
    const r = await write(io, 'session.start', agent ? { key, agent } : { key })
    if (!r) return
    toast({ title: r.summary })
    changed()
  }
  // With no list of agents, the menu still has the default.
  const list = await agents().catch(() => ({ agents: [] }))
  openMenu(anchor, [
    { label: 'Default agent', run: () => void run() },
    ...list.agents.map((a) => ({ label: a.def.name, run: () => void run(a.def.name) })),
  ])
}

type Props = {
  item: Item
  marks: Marks
  now: Date
  plan?: boolean // a plan waits for a read: "Read the plan" takes the place of "Start"
  changed(): void
}

function Action({ item, plan, changed }: Pick<Props, 'item' | 'plan' | 'changed'>) {
  if (plan)
    return (
      <LinkButton small to={`item/${item.key}/plan`}>
        Read the plan
      </LinkButton>
    )
  if (!canWrite.value || item.group === 'done') return null
  return (
    <Button small aria-haspopup="menu" onClick={(e) => void start(e.currentTarget, item.key, changed)}>
      Start
    </Button>
  )
}

export function ItemRow({ item, marks, now, plan = false, changed }: Props) {
  const notes = rowNotes(item, marks)
  // The count of the sub-items has its own column.
  const subs = item.subTotal ? notes.shift() : undefined
  return (
    <Row
      id={item.key}
      to={`item/${item.key}`}
      title={item.title}
      state={rowState(item, marks)}
      k={item.key}
      actions={
        <>
          <Action item={item} plan={plan} changed={changed} />
          <ItemMenu item={item} changed={changed} />
        </>
      }
      cells={[
        subs && <Tag>{subs}</Tag>,
        item.priority,
        <span class="age fact">{age(item.updatedAt, now)}</span>,
      ]}
      end={
        <>
          {notes.map((note) => (
            <Tag key={note}>{note}</Tag>
          ))}
          {!!item.unsent?.count && <UnsentMark tracker={item.unsent.tracker} />}
          {item.unread && <StatusGlyph state="idle" label="Unread" />}
        </>
      }
    />
  )
}
