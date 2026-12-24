type Span = { from: number; to: number; kind: 'work' | 'wait' | 'other' }

type Props = { label: string; spans: Span[]; from: number; to: number; ended?: boolean }

// What an agent did in a time range. A wait is hatched, other time is a thin line.
export function Lane({ label, spans, from, to, ended }: Props) {
  const at = (time: number) => Math.max(0, Math.min(100, ((time - from) / (to - from)) * 100))
  return (
    <div class={ended ? 'lane end' : 'lane'} role="img" aria-label={label} title={label}>
      {spans.map((s) => (
        <i
          key={s.from}
          class={s.kind}
          style={{ left: `${at(s.from)}%`, width: `${at(s.to) - at(s.from)}%` }}
        />
      ))}
    </div>
  )
}
