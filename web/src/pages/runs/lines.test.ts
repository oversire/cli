import { describe, expect, it } from 'vitest'
import cargo from '../../../../internal/checks/verify/testdata/spans/cargo.txt?raw'
import goFailed from '../../../../internal/checks/verify/testdata/spans/go-failed.txt?raw'
import prefix from '../../../../internal/checks/verify/testdata/spans/prefix.txt?raw'
import swift from '../../../../internal/checks/verify/testdata/spans/swift-testing.txt?raw'
import vitest from '../../../../internal/checks/verify/testdata/spans/vitest.txt?raw'
import xctest from '../../../../internal/checks/verify/testdata/spans/xctest.txt?raw'
import { LogBook, lineOfTest } from './lines'

// "unit kind" of each line that has a text.
const read = (log: string) =>
  new LogBook()
    .add(log, true)
    .filter((l) => l.text.trim())
    .map((l) => `${l.unit ?? '-'} ${l.kind ?? '-'}`)

describe('LogBook', () => {
  // The recorded outputs of the daemon tests, so a block of the strip finds its lines.
  it.each<[string, string, string[]]>([
    ['cargo', cargo, ['demo_parts err', 'smoke ok']],
    ['go', goFailed, ['github.com/oversire/cli/verify err', 'github.com/oversire/cli/broken err']],
    [
      'a turbo prefix',
      prefix,
      ['src/ui/strip.test.ts ok', 'github.com/o/r/api ok', 'test/contract.test.ts ok'],
    ],
    ['swift-testing', swift, ['RefTests -', 'Spans of a run ok', 'Spans of a run err', 'RefTests ok']],
    ['vitest', vitest, ['src/ui/strip.test.ts ok', 'test/contract.test.ts ok', '- -']],
    ['XCTest', xctest, ['ContractTests ok', 'MirrorBodyFixtureTests -', '- ok']],
  ])('names the part and the kind of the lines of %s', (_, log, want) => {
    const got = read(log)
    for (const line of want) expect(got).toContain(line)
  })

  it('joins a line of two chunks, and ends the last line', () => {
    const book = new LogBook()
    expect(book.add('one\ntw', false).map((l) => l.text)).toEqual(['one'])
    expect(book.add('o\n\x1b[32m10%\r100%\x1b[0m\r\nlast', false).map((l) => l.text)).toEqual([
      'one',
      'two',
      '100%',
    ])
    expect(book.add('', true).map((l) => l.text)).toEqual(['one', 'two', '100%', 'last'])
  })

  it('finds the line of a failed test', () => {
    const lines = new LogBook().add('=== RUN TestEnd\n--- FAIL: TestEnd (0.03s)\n', true)
    expect(lineOfTest(lines, 'TestEnd')).toBe('1')
    expect(lineOfTest(lines, 'src/a.test.ts > strip > TestEnd')).toBe('1')
    expect(lineOfTest(lines, 'TestOther')).toBeUndefined()
  })
})
