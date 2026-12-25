import type { StatusKind } from './StatusGlyph'

// A meter. label says in words what the parts show.
export function Bar({ label, parts }: { label: string; parts: { percent: number; state?: StatusKind }[] }) {
  return (
    <div class="bar" role="img" aria-label={label} title={label}>
      {parts.map((p, i) => (
        <i key={i} class={p.state} style={{ width: `${p.percent}%` }} />
      ))}
    </div>
  )
}
