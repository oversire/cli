// The one file that loads @xterm/xterm. The terminal shows bytes of an agent, which the page does not trust.
import type { ITheme, Terminal } from '@xterm/xterm'
import { isMac } from '../../shell/keys'
import { type Box, FONT } from './size'

export type PaneOptions = {
  screenReader: boolean
  writable(): boolean
  onData(data: Uint8Array): void
  onLeave(): void
  onLink(url: string): void
  onDraw(): void // one time, after the first draw: the size of a character is then known
}

// The 16 ANSI colors on a dark and on a light background: live_terminal.swift.
const NAMES = [
  'black',
  'red',
  'green',
  'yellow',
  'blue',
  'magenta',
  'cyan',
  'white',
  'brightBlack',
  'brightRed',
  'brightGreen',
  'brightYellow',
  'brightBlue',
  'brightMagenta',
  'brightCyan',
  'brightWhite',
] as const
const DARK =
  '2E3037 E2703A 4CC28E E9A21A 6CB0EC B98AD6 5AB8EC D9DBE0 737883 F08A5F 6FD8A6 F2C04D 8EC4F2 CDA5E3 86CDF2 FFFFFF'
const LIGHT =
  '1E2024 B5532A 1F8A5B 8A6200 2A6FB0 8A55AE 1D7FB8 6B7079 8A8F98 C2510A 00855F A86F00 0B6BB3 7A3FA0 0E6E9E 9EA2AA'

// The box gives the background and the text color of the theme of the page.
function colors(box: HTMLElement): ITheme {
  const style = getComputedStyle(box)
  const [r = 0, g = 0, b = 0] = style.backgroundColor.match(/[\d.]+/g)?.map(Number) ?? []
  const ansi = (r + g + b < 384 ? DARK : LIGHT).split(' ')
  return {
    background: style.backgroundColor,
    foreground: style.color,
    cursor: style.color,
    cursorAccent: style.backgroundColor,
    ...Object.fromEntries(NAMES.map((name, i) => [name, `#${ansi[i]}`])),
  }
}

// The reports that a terminal sends on its own. The runtime answers them already: a second answer
// goes into the agent as text.
function muteReports(term: Terminal): void {
  const stop = () => true
  const { parser } = term
  for (const id of [
    { final: 'c' },
    { prefix: '>', final: 'c' },
    { prefix: '=', final: 'c' },
    { final: 'n' },
    { prefix: '?', final: 'n' },
    { intermediates: '$', final: 'p' },
    { prefix: '?', intermediates: '$', final: 'p' },
    { prefix: '?', final: 'u' },
    { prefix: '>', final: 'q' },
  ])
    parser.registerCsiHandler(id, stop)
  parser.registerDcsHandler({ intermediates: '$', final: 'q' }, stop)
  // A query of a color has "?". A change of a color goes on.
  for (const osc of [4, 10, 11, 12]) parser.registerOscHandler(osc, (data) => data.includes('?'))
}

// Ctrl+. leaves the terminal. Outside a Mac, Ctrl+C with a selection copies and Ctrl+V pastes.
function keys(term: Terminal, o: PaneOptions): void {
  const mac = isMac()
  term.attachCustomKeyEventHandler((e) => {
    if (e.key === '.' && (e.ctrlKey || (mac && e.metaKey))) {
      e.preventDefault()
      if (e.type === 'keydown') o.onLeave()
      return false
    }
    if (mac || !e.ctrlKey || e.shiftKey || e.altKey) return true
    const key = e.key.toLowerCase()
    return !(key === 'v' || (key === 'c' && term.hasSelection()))
  })
}

export async function openPane(box: HTMLElement, o: PaneOptions) {
  const [xterm] = await Promise.all([import('@xterm/xterm'), import('@xterm/xterm/css/xterm.css')])
  // A file that did not load gives no module (vite:preloadError). The page then offers a reload.
  if (!xterm) return undefined
  const term = new xterm.Terminal({
    fontFamily: getComputedStyle(box).getPropertyValue('--mono') || 'monospace',
    fontSize: FONT,
    lineHeight: 1.2,
    scrollback: 5000,
    screenReaderMode: o.screenReader,
    cursorBlink: !matchMedia('(prefers-reduced-motion: reduce)').matches,
    theme: colors(box),
    // Some colors of a program are too light for the background.
    minimumContrastRatio: 4.5,
    // OSC 8 links only, and only http and https. The page asks before it opens one.
    linkHandler: { activate: (_, url) => o.onLink(url), allowNonHttpProtocols: false },
  })
  muteReports(term)
  keys(term, o)
  const send = (data: Uint8Array) => o.writable() && o.onData(data)
  term.onData((text) => send(new TextEncoder().encode(text)))
  term.onBinary((text) => send(Uint8Array.from(text, (c) => c.charCodeAt(0))))
  const drawn = term.onRender(() => {
    drawn.dispose()
    o.onDraw()
  })
  term.open(box)
  return {
    write(data: Uint8Array, reset: boolean, written: () => void): void {
      if (reset) term.reset()
      term.write(data, written)
    },
    resize(cols: number, rows: number): void {
      if (cols > 0 && rows > 0) term.resize(cols, rows)
    },
    // The size of one character at FONT. undefined before the first draw.
    cell(): Box | undefined {
      const screen = box.querySelector<HTMLElement>('.xterm-screen')
      if (!screen?.offsetWidth) return undefined
      const at = FONT / (term.options.fontSize ?? FONT)
      return { width: (screen.offsetWidth / term.cols) * at, height: (screen.offsetHeight / term.rows) * at }
    },
    setFont(size: number): void {
      term.options.fontSize = size
    },
    setScreenReader(on: boolean): void {
      term.options.screenReaderMode = on
    },
    setColors(): void {
      term.options.theme = colors(box)
    },
    // The bytes of an arrow key in the mode of the program.
    arrow(letter: 'A' | 'B' | 'C' | 'D'): string {
      return `\u001b${term.modes.applicationCursorKeysMode ? 'O' : '['}${letter}`
    },
    selection: () => term.getSelection(),
    focus: () => term.focus(),
    dispose: () => term.dispose(),
  }
}

export type Pane = NonNullable<Awaited<ReturnType<typeof openPane>>>
