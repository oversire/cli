import { describe, expect, it } from 'vitest'
import type { QuestionRow, QuestionRowItem } from '../../api/wire/daemon'
import {
  answerRequest,
  answerResult,
  answers,
  choose,
  denyText,
  findQuestion,
  givenText,
  keepText,
  type Picks,
  resultMark,
  typed,
  waitText,
} from './questionModel'

const item = (id: string, kind: QuestionRowItem['kind']): QuestionRowItem => ({
  id,
  kind,
  text: id,
  options: ['yes', 'no'],
  allowsOther: true,
})
const one = item('a', 'single')
const many = item('b', 'multi')
const row = { id: 'daemon:mbp:form:1', machine: 'mbp' } as QuestionRow
const now = Date.parse('2026-10-22T10:00:00Z')

describe('the answer body', () => {
  const steps: [string, (p: Picks) => Picks, object | undefined][] = [
    ['one option', (p) => choose(choose(p, one, 'yes'), one, 'no'), [{ id: 'a', choices: ['no'] }]],
    [
      'a text clears the option',
      (p) => typed(choose(p, one, 'yes'), one, ' else '),
      [{ id: 'a', choices: [], other: 'else' }],
    ],
    ['no answer', (p) => typed(p, one, '  '), undefined],
  ]
  it.each(steps)('%s', (_, step, want) => {
    expect(answers([one], step({}))).toEqual(want)
  })

  it('keeps the checks and the text of an item with many choices', () => {
    const picks = typed(choose(choose(choose({}, many, 'yes'), many, 'no'), many, 'yes'), many, 'also')
    const items = answers([many], picks) ?? []
    expect(answerRequest(row, items, true)).toEqual({
      path: '/v1/questions/form%3A1/answer',
      body: { id: 'form:1', items: [{ id: 'b', choices: ['no'], other: 'also' }] },
    })
    expect(answerRequest(row, items, false)).toEqual({
      path: '/v1/actions/question.answer',
      body: { args: { id: row.id, answers: { b: ['no', 'also'] } } },
    })
    expect(givenText([many], items)).toBe('no, also')
  })
})

describe('the result text', () => {
  it.each([
    [{ result: 'sent' as const }, 200, 'You answered'],
    [{ result: 'alreadyAnswered' as const }, 200, 'Already answered'],
    [{ result: 'gone' as const }, 200, 'The question is gone'],
    [
      { result: 'error' as const, code: 'form_changed', message: 'The question in Orca changed.' },
      502,
      'The question in Orca changed.',
    ],
    [
      { status: 'ok', summary: 'The answer is sent.', data: { result: 'sent' as const } },
      200,
      'You answered',
    ],
    [{ status: 'failed', summary: 'mini does not answer.' }, 200, 'mini does not answer.'],
    [{}, 502, 'HTTP 502'],
  ])('%j', (reply, status, word) => {
    expect(resultMark(answerResult(reply, status)).word).toBe(word)
  })

  it('tells the time', () => {
    expect(waitText('2026-10-22T09:57:00Z', now)).toBe('waits for 3 minutes.')
    expect(denyText('2026-10-22T10:04:30Z', now)).toBe('No answer in 5 min is a deny.')
    expect(denyText('2026-10-22T09:59:00Z', now)).toBe('The time limit is reached.')
    const answerAt = '2026-10-22T10:01:05Z'
    expect(keepText({ state: 'planned', reply: 'Go on.', answerAt }, now)).toBe(
      'Keep going answers "Go on." in 1:05',
    )
  })

  it('finds a question by each form of its id', () => {
    expect(findQuestion([row], row.id)).toBe(row)
    expect(findQuestion([row], 'form:1', 'mbp')).toBe(row)
    expect(findQuestion([row], 'form:1', 'mini')).toBeUndefined()
  })
})
