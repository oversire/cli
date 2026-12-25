// The live terminal of a session: the toolbar, the screen, and the keys of a phone.
import { useEffect, useMemo, useRef, useState } from 'preact/hooks'
import { isMac } from '../../shell/keys'
import { theme } from '../../shell/prefs'
import { useKeys } from '../../shell/registry'
import { announce } from '../../ui/announce'
import { ask } from '../../ui/ask'
import { Button } from '../../ui/Button'
import { Kbd } from '../../ui/Kbd'
import { Switch } from '../../ui/Switch'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { copyText } from './copy'
import type { Feed } from './feed'
import { FONT, fontFor, type Hold, holderText, type SizeEvent, sizeOf, sizeStep } from './size'
import type { SessionStream, StreamState } from './stream'
import { openPane, type Pane } from './terminalModel'

const READER = 'oversire.screenReader'
const PADDING = 16 // of the box, both sides

function storedReader(): boolean {
  try {
    return localStorage.getItem(READER) === '1'
  } catch {
    return false
  }
}

async function openLink(url: string): Promise<void> {
  if (await ask({ title: 'Open this link?', body: url, yes: 'Open' })) {
    window.open(url, '_blank', 'noopener,noreferrer')
  }
}

type Props = { state: StreamState; stream: SessionStream; feed: Feed }

// The size of the box, and the take and give back of the size of the session.
function useSize(pane: Pane | undefined, box: { current: HTMLDivElement | null }, { state, stream }: Props) {
  const hold = useRef<Hold>('none')
  const latest = useRef(state)
  latest.current = state

  const space = () => {
    const el = box.current
    return el && { width: el.clientWidth - PADDING, height: el.clientHeight - PADDING }
  }

  // With the size of this page, the terminal asks for the size of the box. Else the font shrinks to the
  // columns of the holder.
  const refit = () => {
    const at = space()
    const cell = pane?.cell()
    if (!pane || !at || !cell) return
    if (hold.current === 'none') {
      pane.setFont(fontFor(at.width, cell.width, latest.current.cols))
      return
    }
    pane.setFont(FONT)
    const size = sizeOf(at, cell)
    const { cols, rows } = latest.current
    if (size.cols !== cols || size.rows !== rows) stream.send({ type: 'control', ...size })
  }

  const step = (event: SizeEvent) => {
    const { holder, resizable } = latest.current
    const next = sizeStep(hold.current, event, { holder, resizable, window: innerWidth })
    hold.current = next.hold
    const at = space()
    const cell = pane?.cell()
    if (next.send === 'release') stream.send({ type: 'release' })
    // A take goes out also when the size is the same.
    if (next.send === 'control' && at && cell) {
      pane?.setFont(FONT)
      stream.send({ type: 'control', ...sizeOf(at, cell) })
    } else refit()
  }

  // The daemon takes the size back after 10 min, or when the user types in Orca.
  useEffect(() => {
    if (state.holder === 'other' || state.holder === 'desktop') hold.current = 'none'
    const text = holderText(state.holder)
    if (text) announce(text)
  }, [state.holder])

  useEffect(() => {
    pane?.resize(state.cols, state.rows)
    const frame = requestAnimationFrame(refit)
    return () => cancelAnimationFrame(frame)
  }, [pane, state.cols, state.rows])

  const latestStep = useRef(step)
  latestStep.current = step
  const latestFit = useRef(refit)
  latestFit.current = refit
  useEffect(() => {
    const el = box.current
    if (!el) return
    const watch = new ResizeObserver(() => latestFit.current())
    watch.observe(el)
    const hidden = () => document.hidden && latestStep.current('hidden')
    document.addEventListener('visibilitychange', hidden)
    return () => {
      watch.disconnect()
      document.removeEventListener('visibilitychange', hidden)
      latestStep.current('blur')
    }
  }, [])
  return { step, drawn: () => latestFit.current() }
}

export function LiveTerminal(props: Props) {
  const { state, stream, feed } = props
  const box = useRef<HTMLDivElement>(null)
  const bar = useRef<HTMLDivElement>(null)
  const [pane, setPane] = useState<Pane>()
  const [reader, setReader] = useState(storedReader)
  const [line, setLine] = useState('')
  const writable = useRef(state.writable)
  writable.current = state.writable
  const { step, drawn } = useSize(pane, box, props)
  const onDrawn = useRef(drawn)
  onDrawn.current = drawn

  useEffect(() => {
    const el = box.current
    if (!el) return
    let open: Pane | undefined
    let gone = false
    void openPane(el, {
      screenReader: storedReader(),
      writable: () => writable.current,
      onData: (data) => stream.type(data),
      onLeave: () => bar.current?.focus(),
      onLink: (url) => void openLink(url),
      onDraw: () => requestAnimationFrame(() => onDrawn.current()),
    }).then((made) => {
      if (!made) return
      if (gone) return made.dispose()
      open = made
      setPane(made)
      feed.to(made.write)
    })
    // Keys in the terminal are for the agent: no key of the page runs there.
    const keep = (e: KeyboardEvent) => e.stopPropagation()
    el.addEventListener('keydown', keep)
    return () => {
      gone = true
      feed.to(undefined)
      el.removeEventListener('keydown', keep)
      open?.dispose()
    }
  }, [stream, feed])

  const scheme = theme.value
  useEffect(() => {
    const dark = matchMedia('(prefers-color-scheme: dark)')
    const change = () => pane?.setColors()
    const frame = requestAnimationFrame(change)
    dark.addEventListener('change', change)
    return () => {
      cancelAnimationFrame(frame)
      dark.removeEventListener('change', change)
    }
  }, [pane, scheme])

  const leave = isMac() ? '⌘.' : 'Ctrl+.'
  useKeys(
    useMemo(
      () => [
        {
          id: 'terminal.leave',
          title: 'Leave the terminal',
          keys: 'Ctrl+.',
          run: () => bar.current?.focus(),
        },
      ],
      [],
    ),
  )

  const type = (text: string) => stream.type(new TextEncoder().encode(text))
  const phoneKeys: [string, () => string][] = [
    ['Esc', () => '\u001b'],
    ['Tab', () => '\t'],
    ['←', () => pane?.arrow('D') ?? ''],
    ['↑', () => pane?.arrow('A') ?? ''],
    ['↓', () => pane?.arrow('B') ?? ''],
    ['→', () => pane?.arrow('C') ?? ''],
    ['Ctrl+C', () => '\u0003'],
    ['Enter', () => '\r'],
  ]
  const copy = () => {
    const text = pane?.selection()
    if (!text) toast({ title: 'Select text in the terminal first.' })
    else if (!copyText(text)) toast({ title: 'This browser did not copy the text.', state: 'warn' })
  }
  return (
    <>
      <div ref={bar} class="f sq-wrap" role="toolbar" aria-label="Terminal" tabIndex={-1}>
        {holderText(state.holder) && <span class="tag">{holderText(state.holder)}</span>}
        {state.cols > 0 && <span class="tag">{`${state.cols} × ${state.rows}`}</span>}
        <span class="grow" />
        {state.resizable &&
          (state.holder === 'you' ? (
            <Button small onClick={() => step('give')}>
              Give back
            </Button>
          ) : (
            <Button small onClick={() => step('take')}>
              Take control
            </Button>
          ))}
        <Button small icon="copy" onClick={copy}>
          Copy
        </Button>
        <Switch
          label="Screen reader mode"
          checked={reader}
          onChange={(on) => {
            setReader(on)
            pane?.setScreenReader(on)
            try {
              localStorage.setItem(READER, on ? '1' : '0')
            } catch {}
          }}
        />
      </div>
      <div
        ref={box}
        class="sq-term"
        onFocusIn={() => step('focus')}
        onFocusOut={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null)) step('blur')
        }}
      />
      {state.writable ? (
        <>
          <p class="s m">
            Keys go to the session. <Kbd>{leave}</Kbd> leaves the terminal.
          </p>
          <fieldset class="sq-keys">
            <legend class="sr">Keys</legend>
            {phoneKeys.map(([name, data]) => (
              // The focus stays in the terminal, so the soft keyboard stays open.
              <Button key={name} small onPointerDown={(e) => e.preventDefault()} onClick={() => type(data())}>
                {name}
              </Button>
            ))}
          </fieldset>
          <form
            class="f sq-keys"
            onSubmit={(e) => {
              e.preventDefault()
              stream.send({ type: 'send', text: `${line}\r` })
              setLine('')
            }}
          >
            <TextInput
              class="grow"
              aria-label="Send text"
              placeholder="Send text"
              value={line}
              onInput={(e) => setLine(e.currentTarget.value)}
            />
            <Button type="submit" kind="main">
              Send
            </Button>
          </form>
        </>
      ) : (
        state.phase === 'open' && <p class="m">View only.</p>
      )}
    </>
  )
}
