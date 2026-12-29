// Copy of the key functions of arbor/web/src/commands/commands.ts. It adds two-key sequences such as "g h".

type KeyEventLike = Pick<KeyboardEvent, 'key' | 'code' | 'ctrlKey' | 'metaKey' | 'altKey' | 'shiftKey'>

const CODES: Record<string, string> = { '[': 'BracketLeft', ']': 'BracketRight' }
const LEADER = 'g' // the first key of each two-key sequence
const SEQUENCE_MS = 1000

export function isMac(): boolean {
  return /Mac|iPhone|iPad/.test(navigator.platform)
}

function codeOf(key: string): string | undefined {
  if (/^[a-z]$/i.test(key)) return `Key${key.toUpperCase()}`
  if (/^[0-9]$/.test(key)) return `Digit${key}`
  return CODES[key]
}

// A command can have more than one key spec, split by a space: "Mod+k /". "g h" is one spec.
export function keySpecs(keys: string): string[] {
  const parts = keys.split(' ').filter(Boolean)
  return parts[0] === LEADER && parts.length === 2 ? [parts.join(' ')] : parts
}

// Tests a key event against a spec such as "Mod+K" or "Alt+]". Mod is Meta on a Mac and Ctrl on other systems.
export function matchKeys(e: KeyEventLike, keys: string, mac: boolean): boolean {
  const parts = keys.split('+')
  const key = parts.pop() ?? ''
  const mods = new Set(parts)
  const mod = mods.has('Mod')
  if (e.metaKey !== (mods.has('Meta') || (mod && mac))) return false
  if (e.ctrlKey !== (mods.has('Ctrl') || (mod && !mac))) return false
  if (e.altKey !== mods.has('Alt')) return false
  const plain = /^[a-z0-9]$/i.test(key)
  if (mods.has('Shift') ? !e.shiftKey : plain && e.shiftKey) return false
  if (e.key.toLowerCase() === key.toLowerCase()) return true
  // With Alt, the key of a Mac is another character. Use the physical key.
  return e.altKey && e.code === codeOf(key)
}

// Shows a key spec for the platform: "⌘K" on a Mac, "Ctrl+K" on other systems.
export function formatKeys(keys: string, mac: boolean): string {
  const specs = keySpecs(keys)
  if (specs.length > 1) return specs.map((k) => formatKeys(k, mac)).join(' or ')
  if (keys.includes(' ')) {
    return keys
      .split(' ')
      .map((k) => formatKeys(k, mac))
      .join(' then ')
  }
  const names = mac
    ? { Mod: '⌘', Alt: '⌥', Shift: '⇧', Ctrl: '⌃', Meta: '⌘' }
    : { Mod: 'Ctrl', Alt: 'Alt', Shift: 'Shift', Ctrl: 'Ctrl', Meta: 'Meta' }
  const all: Record<string, string> = { ...names, ArrowLeft: '←', ArrowRight: '→' }
  const parts = keys.split('+').map((p) => all[p] ?? p.toUpperCase())
  return parts.join(mac ? '' : '+')
}

// A text with no case and no accents.
export function fold(s: string): string {
  return s
    .normalize('NFD')
    .replace(/\p{Mn}/gu, '')
    .toLowerCase()
}

// Tells that the texts have each word of the query, in any order.
export function hasWords(query: string, ...texts: (string | undefined)[]): boolean {
  const all = fold(texts.filter(Boolean).join(' '))
  return fold(query)
    .split(/\s+/)
    .every((word) => all.includes(word))
}

// Ranks by text: a prefix match first, then a word-start match, then a substring match, then each word in any
// order. Order stays stable.
export function rank<T>(query: string, list: T[], text: (t: T) => string): T[] {
  const q = fold(query.trim())
  if (!q) return list
  const scored: { item: T; score: number }[] = []
  for (const item of list) {
    const t = fold(text(item))
    const score = scoreOf(t, q)
    if (score >= 0) scored.push({ item, score })
  }
  return scored.sort((a, b) => a.score - b.score).map((s) => s.item)
}

function scoreOf(text: string, q: string): number {
  if (text.startsWith(q)) return 0
  const base = text.slice(text.lastIndexOf('/') + 1)
  if (base.startsWith(q)) return 1
  if (new RegExp(`[\\s/_.-]${escapeRe(q)}`).test(text)) return 2
  if (text.includes(q)) return 3
  return hasWords(q, text) ? 4 : -1
}

function escapeRe(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

// A read-only editor takes no text, so the shortcuts work in it.
export function isEditable(t: EventTarget | null): boolean {
  return (
    t instanceof HTMLElement &&
    t.closest('[aria-readonly="true"]') === null &&
    t.closest('input, textarea, select, [contenteditable=""], [contenteditable="true"]') !== null
  )
}

export type KeyPlace = {
  editable: boolean // the focus is in a field
  layer: boolean // a dialog or a menu is open
}

// KeyReader finds the command of each key. In a field, only a key with Mod runs.
export class KeyReader {
  private leader: number | undefined // the time of the first key of a sequence

  constructor(
    private readonly mac: boolean,
    private readonly now: () => number = Date.now,
  ) {}

  // Gives the command of the key, "wait" for the first key of a sequence, else undefined.
  read<C extends { keys?: string }>(e: KeyEventLike, commands: C[], at: KeyPlace): C | 'wait' | undefined {
    if (at.layer || ['Shift', 'Control', 'Alt', 'Meta'].includes(e.key)) return undefined
    const pending = this.leader !== undefined && this.now() - this.leader < SEQUENCE_MS
    this.leader = undefined
    if (pending && !at.editable) {
      const hit = this.find(commands, (spec) => {
        const [first, second] = spec.split(' ')
        return first === LEADER && second !== undefined && matchKeys(e, second, this.mac)
      })
      if (hit) return hit
    }
    const hit = this.find(commands, (spec) => {
      if (spec.includes(' ') || (at.editable && !spec.includes('Mod'))) return false
      return matchKeys(e, spec, this.mac)
    })
    if (hit) return hit
    if (at.editable || !matchKeys(e, LEADER, this.mac)) return undefined
    if (!this.find(commands, (spec) => spec.startsWith(`${LEADER} `))) return undefined
    this.leader = this.now()
    return 'wait'
  }

  private find<C extends { keys?: string }>(commands: C[], test: (spec: string) => boolean): C | undefined {
    return commands.find((c) => c.keys && keySpecs(c.keys).some(test))
  }
}
