import { expect, it } from 'vitest'

// The file system of a Mac ignores case: there, an import of './Home' can find home.ts.
it('has no two modules whose names differ only in case', () => {
  const names = Object.keys(import.meta.glob('./**/*.{ts,tsx}')).map((f) => f.replace(/\.tsx?$/, ''))
  const lower = names.map((n) => n.toLowerCase())
  expect(names.filter((n, i) => lower.indexOf(n.toLowerCase()) !== i)).toEqual([])
})
