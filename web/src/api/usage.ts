// What the usage pages share.
import type { TokenCounts } from './wire/token-usage'

// Reasoning tokens are a part of the output.
export const tokenTotal = (t: TokenCounts): number =>
  t.input + t.output + t.cacheRead + t.cacheWrite5m + t.cacheWrite1h

// "claude-opus-5-5" → "Opus 5.5". Another id stays.
export function modelName(id: string): string {
  const m = /^claude-([a-z])([a-z]*)-(\d+)-(\d+)$/.exec(id)
  return m ? `${m[1]?.toUpperCase()}${m[2]} ${m[3]}.${m[4]}` : id
}
