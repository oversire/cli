import type { AppCallResult } from '../../../api/wire/app-call'

export const changedOn = (machine: string): string => `Changed on ${machine}. Look again.`

// The toast of a write of the settings book.
export function outcome(
  answer: AppCallResult,
  home: string,
): { title: string; body?: string; state: 'pass' | 'warn' | 'fail' } {
  if ((answer.data as { conflict?: boolean } | undefined)?.conflict) {
    return { title: changedOn(home), state: 'warn' }
  }
  if (answer.status === 'ok') return { title: answer.summary, state: 'pass' }
  return { title: 'Not saved', body: answer.summary, state: 'fail' }
}
