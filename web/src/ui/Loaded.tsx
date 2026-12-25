import type { VNode } from 'preact'
import type { Resource } from '../api/resource'
import { Button } from './Button'
import { Status } from './Status'

type Props<T> = {
  of: Resource<T>
  empty?: (data: T) => string | undefined // the text when there is nothing to show
  children: (data: T) => VNode
}

// The loading, error and stale states of a resource.
export function Loaded<T>({ of, empty, children }: Props<T>) {
  const data = of.data.value
  const error = of.error.value
  const retry = (
    <Button small onClick={() => void of.reload()}>
      Retry
    </Button>
  )
  if (data === undefined) {
    if (!error) return <p class="empty">Loading</p>
    return (
      <div class="note" role="alert">
        <Status state="fail">Could not load</Status>
        <span class="grow">{error.message}</span>
        {retry}
      </div>
    )
  }
  const nothing = empty?.(data)
  return (
    <>
      {error && (
        <div class="note">
          <Status state="warn">Old data</Status>
          <span class="grow">{error.message}</span>
          {retry}
        </div>
      )}
      {nothing ? <p class="empty">{nothing}</p> : children(data)}
    </>
  )
}
