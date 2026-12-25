import { describe, expect, it } from 'vitest'
import type { AppCallResult } from '../../../api/wire/app-call'
import { outcome } from './book'

const answer = (status: AppCallResult['status'], summary: string, data?: unknown): AppCallResult => ({
  id: 'a-1',
  status,
  summary,
  data,
})

describe('the toast of a write', () => {
  it.each([
    [answer('ok', 'Sessions settings saved on mbp.'), 'Sessions settings saved on mbp.', undefined, 'pass'],
    [answer('failed', 'x', { conflict: true }), 'Changed on mbp. Look again.', undefined, 'warn'],
    [answer('notAllowed', 'Unknown section.'), 'Not saved', 'Unknown section.', 'fail'],
  ])('%o', (given, title, body, state) => {
    expect(outcome(given, 'mbp')).toEqual(body ? { title, body, state } : { title, state })
  })
})
