// The words, the difference and the edit form of a test map.
import type {
  TestMapKind,
  TestMapRule,
  TestMapSuite,
  TestMapTarget,
  TestMapUnit,
  TestMapView,
} from '../../../api/wire/test-map'

// The repos of the links: "owner/name" stays, an org gives its repos with a map.
export function linkedRepos(github: string[], known: string[]): string[] {
  const repos = github.flatMap((g) =>
    g.includes('/') ? [g] : known.filter((r) => r.startsWith(`${g}/`)).sort(),
  )
  return [...new Set(repos)]
}

const KINDS: Record<TestMapKind, [name: string, unit: string]> = {
  swiftpm: ['SwiftPM', 'test target'],
  go: ['Go', 'package'],
  xcode: ['Xcode', 'test plan'],
  node: ['Node', 'workspace'],
  cargo: ['Cargo', 'crate'],
  ai: ['AI map', 'unit'],
  manual: ['Manual map', 'unit'],
}

export const kindName = (kind: TestMapKind): string => KINDS[kind][0]

export function suiteTitle(suite: TestMapSuite, view?: TestMapView): string {
  const n = view?.graphs?.find((g) => g.suite === suite.id)?.units.length ?? suite.units?.length ?? 0
  return `${kindName(suite.kind)}, ${n} ${KINDS[suite.kind][1]}${n === 1 ? '' : 's'}`
}

export const targetText = (r: TestMapRule): string =>
  r.target === 'all' ? 'All tests' : r.target === 'none' ? 'No tests' : (r.units ?? []).join(', ')

export type UnitRow = { name: string; reads: string[]; deps?: number; args: string; source: string }

// A suite with a build graph shows the units of the graph. Else it shows its own units.
export function unitRows(suite: TestMapSuite, view: TestMapView): UnitRow[] {
  const graph = view.graphs?.find((g) => g.suite === suite.id)
  if (graph) {
    return graph.units.map((u) => ({
      name: u.label ?? u.name,
      reads: u.reads.map((r) => (r.deep ? `${r.path}/**` : r.path)),
      ...(u.deps && { deps: u.deps.length }),
      args: (u.args ?? []).join(' '),
      source: 'Adapter',
    }))
  }
  const source = suite.kind === 'manual' ? 'You' : 'AI'
  return (suite.units ?? []).map((u) => ({
    name: u.name,
    reads: u.globs,
    args: (u.args ?? []).join(' '),
    source,
  }))
}

const unitLine = (u: TestMapUnit) =>
  `unit ${u.name}: ${u.globs.join(', ')}${u.args ? ` (${u.args.join(' ')})` : ''}`
const ruleLine = (r: TestMapRule) => `rule ${r.glob} → ${targetText(r)}`

export type DiffLine = { sign: '+' | '−'; text: string }

// The changes from one list of suites to another.
export function suiteDiff(old: TestMapSuite[], next: TestMapSuite[]): DiffLine[] {
  const lines: DiffLine[] = []
  const ids = [...new Set([...old, ...next].map((s) => s.id))]
  for (const id of ids) {
    const at = ids.length > 1 ? `${id}: ` : ''
    const a = old.find((s) => s.id === id)
    const b = next.find((s) => s.id === id)
    for (const line of [unitLine, ruleLine] as const) {
      const of = (s: TestMapSuite | undefined) =>
        line === unitLine ? (s?.units ?? []).map(unitLine) : (s?.rules ?? []).map(ruleLine)
      const was = of(a)
      const now = of(b)
      for (const t of was.filter((t) => !now.includes(t))) lines.push({ sign: '−', text: at + t })
      for (const t of now.filter((t) => !was.includes(t))) lines.push({ sign: '+', text: at + t })
    }
  }
  return lines
}

export function diffSummary(lines: DiffLine[]): string {
  if (!lines.length) return 'No changes'
  const n = (sign: string) => lines.filter((l) => l.sign === sign).length
  return `${n('+')} added, ${n('−')} removed`
}

// The editor keeps the text of each list as the user types it.
type DraftUnit = { name: string; globs: string; args: string }
type DraftRule = Omit<TestMapRule, 'units'> & { units: string }
export type DraftSuite = Omit<TestMapSuite, 'units' | 'rules'> & { units: DraftUnit[]; rules: DraftRule[] }

export const toDraft = (suites: TestMapSuite[]): DraftSuite[] =>
  suites.map((s) => ({
    ...s,
    units: (s.units ?? []).map((u) => ({
      name: u.name,
      globs: u.globs.join(', '),
      args: (u.args ?? []).join(' '),
    })),
    rules: (s.rules ?? []).map((r) => ({ ...r, units: (r.units ?? []).join(', ') })),
  }))

const list = (text: string, by: RegExp = /,/) =>
  text
    .split(by)
    .map((t) => t.trim())
    .filter(Boolean)

export const fromDraft = (draft: DraftSuite[]): TestMapSuite[] =>
  draft.map(({ units, rules, ...s }) => ({
    ...s,
    ...(units.length && {
      units: units.map((u) => {
        const args = list(u.args, /\s+/)
        return { name: u.name.trim(), globs: list(u.globs), ...(args.length && { args }) }
      }),
    }),
    ...(rules.length && {
      rules: rules.map(({ units: names, ...r }) => ({
        ...r,
        glob: r.glob.trim(),
        ...(r.target === 'units' && { units: list(names) }),
      })),
    }),
  }))

const unitProblem = (u: TestMapUnit): string | undefined => {
  if (!u.name) return 'Each unit needs a name.'
  return u.globs.length ? undefined : `The unit ${u.name} needs at least one glob.`
}

const ruleProblem = (r: TestMapRule): string | undefined => {
  if (!r.glob) return 'Each rule needs a glob.'
  if (r.target !== 'units' || r.units?.length) return undefined
  return `The rule ${r.glob} needs at least one unit.`
}

// The first problem of the suites, in words.
export const problem = (suites: TestMapSuite[]): string | undefined =>
  suites
    .flatMap((s) => [...(s.units ?? []).map(unitProblem), ...(s.rules ?? []).map(ruleProblem)])
    .find(Boolean)

// The suites with a new rule for each unmapped folder. The editor opens with them.
export function withUnmapped(view: TestMapView, target: TestMapTarget): TestMapSuite[] {
  const [first = { id: 'manual:.', kind: 'manual' as const, root: '.' }, ...rest] = view.suites
  const rules = (view.unmapped?.dirs ?? []).map((d) => ({
    glob: `${d.dir}/**`,
    target,
    source: 'user' as const,
  }))
  return [{ ...first, rules: [...(first.rules ?? []), ...rules] }, ...rest]
}
