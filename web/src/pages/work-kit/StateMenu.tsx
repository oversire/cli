import { canWrite } from '../../api/session'
import { Button } from '../../ui/Button'
import { Tag } from '../../ui/Tag'
import { type ItemFacts, openStates } from './ItemMenu'

// The state of an item. With full access it is a button that moves the item.
export function StateMenu({ item, changed }: { item: ItemFacts; changed(): void }) {
  const name = item.status ?? 'No state'
  if (!canWrite.value) return <Tag>{name}</Tag>
  return (
    <Button
      small
      icon="down"
      aria-haspopup="menu"
      aria-label={`State: ${name}`}
      onClick={(e) => void openStates(e.currentTarget, item, changed)}
    >
      {name}
    </Button>
  )
}
