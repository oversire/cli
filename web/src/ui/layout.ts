// Copy of visibleRange of arbor/web/src/workbench/layout.ts.
export function visibleRange(
  scrollTop: number,
  height: number,
  rowHeight: number,
  count: number,
  overscan: number,
): { start: number; end: number } {
  if (count <= 0 || rowHeight <= 0) return { start: 0, end: 0 }
  const first = Math.floor(Math.max(0, scrollTop) / rowHeight)
  const last = Math.ceil((Math.max(0, scrollTop) + Math.max(0, height)) / rowHeight)
  const start = Math.min(count, Math.max(0, first - overscan))
  return { start, end: Math.min(count, Math.max(start, last + overscan)) }
}
