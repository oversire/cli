// The size of the terminal: the fit of a box, and when the page takes the size and gives it back.
import type { LeaseHolder } from '../../api/wire/session-stream'

export type Box = { width: number; height: number }

export const FONT = 12
const MIN_FONT = FONT / 2 // 50 % at most, then the box scrolls
export const WIDE = 760 // a narrower window takes the size only with the button

// The columns and rows that fit a box. cell is the size of one character at FONT.
export function sizeOf(box: Box, cell: Box): { cols: number; rows: number } {
  const most = (space: number, part: number, least: number) => Math.max(least, Math.floor(space / part))
  return { cols: most(box.width, cell.width, 20), rows: most(box.height, cell.height, 5) }
}

// The font that shows all columns of the holder.
export function fontFor(width: number, cellWidth: number, cols: number): number {
  const scale = width / (cellWidth * cols)
  return Math.max(MIN_FONT, Math.min(FONT, Math.floor(FONT * scale * 2) / 2))
}

// Who took the size on this page: the focus of the terminal, or the button.
export type Hold = 'none' | 'focus' | 'button'
export type SizeEvent = 'focus' | 'blur' | 'hidden' | 'take' | 'give'
export type Lease = { holder: LeaseHolder; resizable: boolean; window: number }
export type Step = { hold: Hold; send?: 'control' | 'release' }

export function sizeStep(hold: Hold, event: SizeEvent, at: Lease): Step {
  if (event === 'take') return at.resizable ? { hold: 'button', send: 'control' } : { hold }
  if (event === 'give') return { hold: 'none', send: 'release' }
  if (event === 'focus') {
    const takes = hold === 'none' && at.resizable && at.holder !== 'other' && at.window >= WIDE
    return takes ? { hold: 'focus', send: 'control' } : { hold }
  }
  // A size from the focus goes back on blur, on a hidden tab and on leave.
  return hold === 'focus' ? { hold: 'none', send: 'release' } : { hold }
}

const HOLDERS: Record<LeaseHolder, string> = {
  you: 'You control the size',
  other: 'Another viewer has the size',
  desktop: 'The desktop has the size',
  none: '',
}
export const holderText = (holder: LeaseHolder) => HOLDERS[holder]
