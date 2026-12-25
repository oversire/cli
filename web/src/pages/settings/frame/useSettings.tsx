import type { VNode } from 'preact'
import { errorText, get, send } from '../../../api/client'
import { type Resource, useResource } from '../../../api/resource'
import { session } from '../../../api/session'
import type { AppCallResult } from '../../../api/wire/app-call'
import { Loaded } from '../../../ui/Loaded'
import { toast } from '../../../ui/toast'
import { outcome } from './book'
import type { PageId } from './pages'

export type Section =
  | 'repos'
  | 'ci'
  | 'projects'
  | 'linking'
  | 'agents'
  | 'aiJobs'
  | 'sessions'
  | 'engine'
  | 'notices'
  | 'snap'
  | 'backup'
export type Shown = { value: Record<string, unknown>; hash: string }

async function read(section: Section, signal: AbortSignal): Promise<Shown> {
  const answer = await get<AppCallResult>('/v1/actions/settings.show', {
    query: { args: JSON.stringify({ section }) },
    signal,
  })
  const shown = (answer.data as { sections?: Record<string, Shown> } | undefined)?.sections?.[section]
  if (!shown) throw new Error(answer.summary)
  return shown
}

// One section of the shared settings.
export function useSettings(section: Section) {
  // A write of the book changes the settings doc of the feed: that is "state/feed".
  const book = useResource(`settings:${section}`, (signal) => read(section, signal), [
    'state/store',
    'state/group',
    'state/feed',
  ])
  // Gives true when the daemon took the write. Then, and after a conflict, it reads the section again.
  const write = async (id: string, args: object): Promise<boolean> => {
    let ok = false
    try {
      const answer = await send<AppCallResult>('POST', `/v1/actions/${id}`, { args: { section, ...args } })
      ok = answer.status === 'ok'
      toast(outcome(answer, session.value?.home ?? ''))
    } catch (err) {
      toast({ title: 'Not saved', body: errorText(err), state: 'fail' })
    }
    await book.reload()
    return ok
  }
  return {
    book,
    // One control. The keys are paths in the section, for example "ci.approve".
    set: (values: Record<string, unknown>) => write('settings.set', { values }),
    // A form. baseHash is the hash of the value that the form opened with.
    patch: (value: Record<string, unknown>, baseHash: string) => write('settings.patch', { value, baseHash }),
  }
}

type Props = { of: Resource<Shown>; page: PageId; children: (shown: Shown) => VNode }

// The states of a section. A member daemon has no settings book: the page links to the home.
export function SettingsBody({ of, page, children }: Props) {
  const s = session.value
  if (of.error.value?.status !== 404 || !s || s.machine === s.home) {
    return <Loaded of={of}>{children}</Loaded>
  }
  const text = `Open the settings on ${s.home}`
  return (
    <p>
      {/^https?:\/\//.test(s.homeUrl ?? '') ? (
        <a class="lk" href={`${s.homeUrl}settings/${page}`}>
          {text}
        </a>
      ) : (
        text
      )}
    </p>
  )
}
