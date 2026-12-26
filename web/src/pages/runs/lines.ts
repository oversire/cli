// The lines of a Verify log, from its chunks: the kind of each line and the part that wrote it.
// The patterns are those of cli/internal/checks/verify/spans.go.
import type { LogLine } from '../../ui/log'

// biome-ignore lint/suspicious/noControlCharactersInRegex: the start of an ANSI code
const ANSI = /\x1b\[[0-9;?]*[A-Za-z]/g
const PREFIX = /^\S+(?: \S+)?: / // of turbo or pnpm
const GO = /^(?:ok|FAIL)\s+(\S+)(?:\s+\d+(?:\.\d+)?s\b|\s+\(cached\)|\s+\[(?:build|setup) failed\])/
const VITEST = /^\s*[✓❯×↓]\s+(?:.*?\s)?(\S+\.[cm]?[jt]sx?)\s+\(\d+ tests?\b/
const VITEST_FAIL = /^\s*(?:FAIL|❯)\s+(?:.*?\s)?(\S+\.[cm]?[jt]sx?)\s+>/
const XCTEST = /^Test Suite '(.+)' (started|passed|failed) at /
const SWIFT = /^[^\sA-Za-z0-9]+\s+Suite (.+?) (started\.|passed after |failed after )/
const CARGO = /^\s*Running .*\((?:\S*\/)?target\/(?:\S*\/)?([^/\s]+?)(?:-[0-9a-f]{8,})?(?:\.exe)?\)$/
const CARGO_END = /^test result: (?:ok|FAILED)\./
const WHOLE = /^(?:All|Selected) tests$|\.xctest$/ // XCTest suites that are no part

const KINDS: [NonNullable<LogLine['kind']>, RegExp][] = [
  ['note', /^\[OverSire|^OverSire:/],
  ['cmd', /^(?:\$|>|\+) /],
  [
    'err',
    /^\s*(?:FAIL\b|--- FAIL|✗|✘|×|panic:|Error:|error(?:\[\w+\])?:)|: error:|^Test (?:Case|Suite) .* failed|^test .* FAILED$/,
  ],
  ['ok', /^\s*(?:ok\s|PASS\b|✓|✔)|^test result: ok|^Test Suite .* passed/],
]

type Row = { text: string; kind: LogLine['kind']; unit: string | undefined }

export class LogBook {
  private readonly rows: Row[] = []
  private partial = ''
  private open: string[] = [] // the suites that run now, the inner one last
  private file: string | undefined // of vitest
  private loose = 0 // the first line that no Go result claims

  // Adds a chunk, and gives the lines up to now. The last chunk ends the last line.
  add(chunk: string, done: boolean): LogLine[] {
    const texts = (this.partial + chunk).split('\n')
    this.partial = texts.pop() ?? ''
    if (done && this.partial) {
      texts.push(this.partial)
      this.partial = ''
    }
    for (const text of texts) this.line(text)
    return this.rows.map((r, i) => ({ id: `${i}`, text: r.text, kind: r.kind, unit: r.unit }))
  }

  private line(raw: string): void {
    // A progress line writes over itself.
    const text = raw.replace(ANSI, '').replace(/\r+$/, '').split('\r').pop() ?? ''
    const bare = text.replace(PREFIX, '')
    if (GO.test(bare)) this.file = undefined // a Go result is a part of its own
    const unit = this.unitOf(text) ?? this.unitOf(bare)
    this.rows.push({
      text,
      kind: KINDS.find(([, p]) => p.test(text) || p.test(bare))?.[0],
      unit: unit ?? this.current(),
    })
    this.close(bare)
    this.claim(bare)
  }

  private current(): string | undefined {
    return this.open.at(-1) ?? this.file
  }

  // The unit that this line starts or names.
  private unitOf(text: string): string | undefined {
    const file = VITEST.exec(text)?.[1] ?? VITEST_FAIL.exec(text)?.[1]
    if (file) {
      this.file = file
      return file
    }
    if (/^\s*(?:Test Files|Tests)\s+\d/.test(text)) this.file = undefined
    const [, xc, state] = XCTEST.exec(text) ?? []
    const [, swift, verb] = SWIFT.exec(text) ?? []
    const name = xc ?? swift?.replace(/^"|"$/g, '')
    if (name && !WHOLE.test(name)) {
      if (state === 'started' || verb === 'started.') this.open.push(name)
      return name
    }
    const target = CARGO.exec(text)?.[1]
    if (target) this.open.push(target)
    return target
  }

  private close(text: string): void {
    const [, xc, state] = XCTEST.exec(text) ?? []
    const [, swift, verb] = SWIFT.exec(text) ?? []
    const name = xc ?? swift?.replace(/^"|"$/g, '')
    if (name && state !== 'started' && verb !== 'started.') this.open = this.open.filter((n) => n !== name)
    if (CARGO_END.test(text)) this.open.pop()
  }

  // Go prints the name of a package after its lines.
  private claim(text: string): void {
    const pkg = GO.exec(text)?.[1]
    if (!pkg) return
    for (const row of this.rows.slice(this.loose)) row.unit ??= pkg
    this.loose = this.rows.length
  }
}

// The line that shows a failed test: an error line with its name, else a line with its name.
export function lineOfTest(lines: LogLine[], test: string): string | undefined {
  const last = test.split(/ > |\s/).pop() ?? test
  for (const name of [test, last]) {
    const found =
      lines.find((l) => l.kind === 'err' && l.text.includes(name)) ?? lines.find((l) => l.text.includes(name))
    if (found) return found.id
  }
  return undefined
}
