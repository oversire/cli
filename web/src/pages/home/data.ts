// The reads that the page and the nav badge of Home share.
import { resource } from '../../api/resource'
import { needs, read } from '../work-kit/reads'
import { Delayed } from './answers'
import type { Question } from './model'

// The changes of what waits.
const changes = [
  'state/sessions',
  'state/store',
  'state/feed',
  'state/reviews',
  'state/runs',
  'kind/wait.*',
  'kind/question.*',
] as const

export const needsNow = resource('needs', needs, changes)
export const questions = resource(
  'home.questions',
  (signal) => read<{ questions: Question[] }>('question.list', {}, signal),
  changes,
)
export const delayed = new Delayed()
