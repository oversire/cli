// The reads that the page and the nav badge of Home share.
import { resource } from '../../api/resource'
import { needs, read } from '../work-kit/reads'
import { Delayed } from './answers'
import type { Question } from './model'

// The frames that change what waits.
const changes = {
  poke: true,
  store: true,
  mirror: true,
  review: true,
  runbookRun: true,
  conductRun: true,
  event: (frame: Record<string, unknown>) =>
    /^(wait|question)\./.test((frame.event as { kind?: string } | undefined)?.kind ?? ''),
} as const

export const needsNow = resource('needs', needs, changes)
export const questions = resource(
  'home.questions',
  (signal) => read<{ questions: Question[] }>('question.list', {}, signal),
  changes,
)
export const delayed = new Delayed()
