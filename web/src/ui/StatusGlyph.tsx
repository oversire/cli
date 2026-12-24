import type { VNode } from 'preact'

// Each status has a shape and a color. A word or an accessible name is always with it.
export type StatusKind =
  | 'run'
  | 'you'
  | 'pass'
  | 'fail'
  | 'warn'
  | 'wait'
  | 'queue'
  | 'stop'
  | 'idle'
  | 'plan'

// The word of each state, for a name that no text near gives.
export const STATE_WORDS: Record<StatusKind, string> = {
  run: 'Runs',
  you: 'Needs you',
  pass: 'Passed',
  fail: 'Failed',
  warn: 'Warning',
  wait: 'Waits',
  queue: 'Queued',
  stop: 'Canceled',
  idle: 'Idle',
  plan: 'Planned',
}

// The inner mark of a filled shape has the color of the ground behind it.
const cut = {
  fill: 'none',
  stroke: 'var(--on, var(--panel))',
  'stroke-width': 1.8,
  'stroke-linecap': 'round',
  'stroke-linejoin': 'round',
} as const
const line = { fill: 'none', stroke: 'currentColor', 'stroke-width': 1.7 } as const

const GLYPHS: Record<StatusKind, () => VNode> = {
  run: () => (
    <>
      <g class="spin">
        <path d="M8 2a6 6 0 1 1-6 6" {...line} stroke-width="2" stroke-linecap="round" />
      </g>
      <circle cx="8" cy="8" r="2" fill="currentColor" />
    </>
  ),
  you: () => (
    <>
      <rect x="3" y="3" width="10" height="10" rx="1.8" transform="rotate(45 8 8)" fill="currentColor" />
      <path d="M8 5v3.4M8 10.8v.01" {...cut} />
    </>
  ),
  pass: () => (
    <>
      <circle cx="8" cy="8" r="6.8" fill="currentColor" />
      <path d="m5.2 8.2 2 2 3.6-4" {...cut} />
    </>
  ),
  fail: () => (
    <>
      <rect x="1.6" y="1.6" width="12.8" height="12.8" rx="3" fill="currentColor" />
      <path d="m5.6 5.6 4.8 4.8M10.4 5.6l-4.8 4.8" {...cut} />
    </>
  ),
  warn: () => (
    <>
      <path
        d="M8 1.8 14.8 14H1.2z"
        fill="currentColor"
        stroke="currentColor"
        stroke-width="1"
        stroke-linejoin="round"
      />
      <path d="M8 6.2v3.2M8 11.7v.01" {...cut} />
    </>
  ),
  wait: () => (
    <>
      <circle cx="8" cy="8" r="6" {...line} />
      <path d="M8 4.8V8l2.2 1.4" {...line} stroke-linecap="round" stroke-linejoin="round" />
    </>
  ),
  queue: () => <circle cx="8" cy="8" r="6" {...line} stroke-width="1.8" stroke-dasharray="2.6 2.1" />,
  stop: () => (
    <>
      <circle cx="8" cy="8" r="6" {...line} />
      <path d="m4 12 8-8" {...line} />
    </>
  ),
  idle: () => <circle cx="8" cy="8" r="3" fill="currentColor" />,
  plan: () => (
    <>
      <path d="M8 2a6 6 0 0 1 0 12z" fill="currentColor" />
      <circle cx="8" cy="8" r="6" {...line} />
    </>
  ),
}

// label is the accessible name. Give it when no word is near.
export function StatusGlyph({ state, label }: { state: StatusKind; label?: string }) {
  const Shape = GLYPHS[state]
  const props = { class: `g ${state}`, viewBox: '0 0 16 16' }
  return label ? (
    <svg {...props} role="img" aria-label={label}>
      <Shape />
    </svg>
  ) : (
    <svg {...props} aria-hidden="true">
      <Shape />
    </svg>
  )
}
