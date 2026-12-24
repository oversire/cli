// The slots in use. A used slot is full, a free slot is an outline.
export function Slots({ used, total, label }: { used: number; total: number; label: string }) {
  return (
    <span class="slots" role="img" aria-label={label} title={label}>
      {Array.from({ length: total }, (_, i) => (
        <i key={i} class={i < used ? 'on' : undefined} />
      ))}
    </span>
  )
}
