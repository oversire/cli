import { describe, expect, it } from 'vitest'
import type { SessionOptions, SessionProject } from '../../api/wire/daemon'
import { addFiles, blocker, type Form, intakeBlocker, itemKey, pasteName, projectOf } from './newSessionModel'

const project: SessionProject = { key: 'ABC', name: 'Alpha', folder: '/w/abc', agent: 'claude', intake: true }
const options: SessionOptions = {
  projects: [project],
  agents: ['claude'],
  machines: [],
  machine: 'mini',
  intake: false,
  maxBytes: 2 << 20,
}
const form: Form = { project, prompt: 'Fix it', files: [], intake: false }
const big = [{ size: 3 << 20 }]

describe('the blockers', () => {
  it.each<[string, Partial<Form>, string | undefined, string | undefined]>([
    ['is ready', {}, undefined, undefined],
    ['has no project', { project: undefined }, 'Choose a project.', 'Choose a project.'],
    [
      'has intake off',
      { project: { ...project, intake: false }, intake: true },
      'Intake is off for ABC.',
      'Intake is off for ABC.',
    ],
    [
      'has no folder',
      { project: { key: 'ABC', name: 'Alpha', agent: 'claude', intake: true } },
      'Set the folder of ABC in the project settings.',
      undefined,
    ],
    ['has no text', { prompt: ' ' }, 'Type a prompt or attach a file.', 'Type a prompt or attach a file.'],
    ['has only a file', { prompt: '', files: [{ size: 1 }] }, undefined, undefined],
    ['has large files', { files: big }, 'Files are over 2 MB. Turn on intake to send them.', undefined],
    ['sends large files to the intake', { files: big, intake: true }, undefined, undefined],
  ])('%s', (_, change, start, intake) => {
    expect(blocker(options, { ...form, ...change })).toBe(start)
    expect(intakeBlocker(options, { ...form, ...change })).toBe(intake)
  })

  it('asks for a project when none is tracked', () => {
    expect(blocker({ ...options, projects: [] }, form)).toBe('Track a project first.')
  })
})

describe('the fields', () => {
  it.each([
    [' abc-12 ', 'ABC-12'],
    ['fix ABC-12', ''],
    ['ABC-', ''],
  ])('reads the item key of "%s"', (text, key) => expect(itemKey(text)).toBe(key))

  it('finds a project by its key or its name', () => {
    expect([' abc', 'alpha', 'al'].map((t) => projectOf(options.projects, t)?.key)).toEqual([
      'ABC',
      'ABC',
      undefined,
    ])
  })

  it('gives each pasted image its own name, and keeps one file for each name and size', () => {
    expect(pasteName(['pasted-1.png', 'a.txt'])).toBe('pasted-2.png')
    const a = { name: 'a', size: 1 }
    expect(addFiles([a], [{ ...a }, { name: 'a', size: 2 }])).toEqual([a, { name: 'a', size: 2 }])
  })
})
