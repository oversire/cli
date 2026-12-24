import { signal } from '@preact/signals'

// The text of the polite live region.
export const announcement = signal('')

export function announce(text: string): void {
  // The same text again is read only when the content changes.
  announcement.value = announcement.peek() === text ? `${text}\u00a0` : text
}
