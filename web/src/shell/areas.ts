import type { PageArea } from './registry'

// Each pages/<area>/index.tsx has one export: area.
export const areas: PageArea[] = Object.values(
  import.meta.glob<{ area: PageArea }>('../pages/*/index.tsx', { eager: true }),
).map((m) => m.area)
