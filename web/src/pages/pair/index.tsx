import { useEffect, useMemo, useRef } from 'preact/hooks'
import { session } from '../../api/session'
import type { WebAccess } from '../../api/wire/web'
import type { PageArea } from '../../shell/registry'
import { href, navigate } from '../../shell/router'
import { mark } from '../../shell/Sidebar'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Options } from '../../ui/Options'
import { PageHead } from '../../ui/PageHead'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { Pairing, type Step } from './code'
import './pair.css'

const TEXT: Record<Step, [title: string, answer: string]> = {
  code: [
    'Open this browser on OverSire',
    'On your home machine, run oversire web pair. Then type the code that it shows.',
  ],
  access: ['Choose what this browser can do', 'You can change this later on your home machine.'],
  ready: ['This browser is ready', 'It has its own access. You can remove it on your home machine.'],
}

const ACCESS: { value: WebAccess; label: string; hint: string }[] = [
  {
    value: 'full',
    label: 'Full access',
    hint: 'Read, answer, merge and change the settings. Choose this for your own computer.',
  },
  {
    value: 'answer',
    label: 'Read and answer',
    hint: 'Read all pages and answer the agents. Choose this for a phone or a tablet.',
  },
]

function Pair() {
  const model = useMemo(() => new Pairing(), [])
  const form = useRef<HTMLFormElement>(null)
  const fields = useRef<(HTMLInputElement | null)[]>([])
  const step = model.step.value
  const error = model.error.value
  const focus = (i: number | undefined) => {
    if (i !== undefined) fields.current[i]?.focus()
  }

  // A browser on the home machine needs no code.
  const local = session.value?.local
  useEffect(() => {
    if (local) navigate('', { replace: true })
  }, [local])

  // Each step starts at its first control. An effect runs after the shell focuses the title.
  useEffect(() => {
    const el = form.current
    const first =
      el?.querySelector<HTMLElement>('input:checked') ?? el?.querySelector<HTMLElement>('input, a')
    first?.focus()
    announce(TEXT[step][0])
  }, [step])

  const [title, answer] = TEXT[step]
  return (
    <div class="pair">
      {mark}
      <PageHead title={title} answer={answer} />
      <form
        ref={form}
        onSubmit={(e) => {
          e.preventDefault()
          void model.next().then(focus)
        }}
      >
        {step === 'code' && (
          <fieldset class="digits">
            <legend class="sr">Pairing code</legend>
            {model.digits.value.map((digit, i) => (
              <input
                key={i}
                ref={(el) => {
                  fields.current[i] = el
                }}
                class="inp"
                inputMode="numeric"
                autocomplete="off"
                aria-label={`Digit ${i + 1}`}
                aria-invalid={error ? true : undefined}
                aria-describedby={error ? 'pair-error' : undefined}
                value={digit}
                onFocus={(e) => e.currentTarget.select()}
                onInput={(e) => focus(model.type(i, e.currentTarget.value))}
                onKeyDown={(e) => {
                  if (e.key !== 'Backspace') return
                  const before = model.back(i)
                  if (before === undefined) return
                  e.preventDefault()
                  focus(before)
                }}
              />
            ))}
          </fieldset>
        )}
        {step === 'access' && (
          <Options
            label="Access"
            options={ACCESS}
            value={model.access.value}
            onChange={(v) => {
              model.access.value = v as WebAccess
            }}
          />
        )}
        {error && (
          <p id="pair-error" class="s f" role="alert">
            <StatusGlyph state="fail" label="Error" />
            {error}
          </p>
        )}
        {step === 'ready' ? (
          // A full load: the app starts again with the new session.
          <a class="btn main" href={href('')}>
            Open OverSire
          </a>
        ) : (
          <Button type="submit" kind="main" disabled={model.sending.value}>
            Go on
          </Button>
        )}
      </form>
    </div>
  )
}

export const area: PageArea = { routes: [{ path: 'pair', view: Pair, bare: true }] }
