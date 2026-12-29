import type { FunctionComponent, JSX } from 'preact'
import type { EpicView } from '../../api/wire/work'
import type { RouteProps } from '../../shell/registry'
import { Loaded } from '../../ui/Loaded'
import { useEpic } from '../work-kit/reads'

export type Body = { view: EpicView; reload(): void; query: URLSearchParams }

// A tab of the epic page: it draws after the epic loads.
export function withEpic(Draw: FunctionComponent<Body>): (props: RouteProps) => JSX.Element {
  return function EpicTab({ params, query }: RouteProps) {
    const epic = useEpic(params)
    return (
      <Loaded of={epic}>
        {(view) => <Draw view={view} query={query} reload={() => void epic.reload()} />}
      </Loaded>
    )
  }
}
