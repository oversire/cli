// The edits of one open basket. Each change goes to the daemon after a short pause.

import { useEffect, useState } from 'preact/hooks'
import { ApiError, errorText } from '../../api/client'
import type { SnapBasket } from '../../api/wire/snap'
import { navigate } from '../../shell/router'
import { toast } from '../../ui/toast'
import { putBasket } from './api'
import { type Draft, draftOf, History, rebase, Saver, same } from './model'

const PAUSE_MS = 600

export function useDraft(basket: SnapBasket, reload: () => Promise<void>) {
  const [history, setHistory] = useState(() => new History(draftOf(basket.shots)))
  const [project, setProject] = useState(basket.project)
  const [error, setError] = useState<string>()
  // The newest values, for a save that runs after this render.
  const [s] = useState(() => ({
    saver: new Saver(basket.revision, putBasket(basket.id)),
    history,
    base: basket.shots,
    saved: draftOf(basket.shots),
    project: basket.project,
    savedProject: basket.project,
    last: Promise.resolve(true),
  }))

  const update = (next: History) => {
    s.history = next
    setHistory(next)
  }

  const pick = (next: string) => {
    s.project = next
    setProject(next)
  }

  async function save(shots: Draft, to: string): Promise<boolean> {
    const before = { shots: s.saved, project: s.savedProject }
    s.saved = shots
    s.savedProject = to
    try {
      const b = await s.saver.save(to, shots)
      s.base = b.shots
      setError(undefined)
      if (!b.shots.length) navigate('snap', { replace: true })
      else void reload()
      return true
    } catch (err) {
      // A newer load can be in already. Then it wins.
      if (s.saved === shots) Object.assign(s, { saved: before.shots, savedProject: before.project })
      if (to !== before.project) {
        pick(before.project)
        toast({ title: 'The project is not changed', body: errorText(err), state: 'fail' })
      } else setError(errorText(err))
      if (err instanceof ApiError && err.status === 409) void reload()
      return false
    }
  }

  // Saves now. It gives false when the daemon does not have the edits.
  const flush = (): Promise<boolean> => {
    if (!same(s.history.now, s.saved) || s.project !== s.savedProject) s.last = save(s.history.now, s.project)
    return s.last
  }

  useEffect(() => {
    if (!s.saver.seen(basket.revision)) return
    const merged = rebase(s.history.now, s.base, basket.shots)
    Object.assign(s, { base: basket.shots, saved: draftOf(basket.shots), savedProject: basket.project })
    pick(basket.project)
    update(new History(merged))
  }, [basket])

  useEffect(() => {
    const timer = setTimeout(() => void flush(), PAUSE_MS)
    return () => clearTimeout(timer)
  }, [history.now, project])

  // Leaving the page saves too.
  useEffect(() => () => void flush(), [])

  return {
    history,
    project,
    error,
    dirty: !same(history.now, s.saved) || project !== s.savedProject,
    flush,
    change: (next: Draft, tag?: string) => update(s.history.change(next, tag)),
    undo: () => update(s.history.undo()),
    redo: () => update(s.history.redo()),
    // A removed screenshot has no picture any more, so the older steps go away.
    cut: (next: Draft) => {
      update(new History(next))
      void flush()
    },
    setProject: (next: string) => {
      pick(next)
      void flush()
    },
  }
}
