// The MCP server of the home: its address, its access keys and the steps for each client.
import { effect, signal } from '@preact/signals'
import type { ComponentChildren } from 'preact'
import { useLayoutEffect, useRef, useState } from 'preact/hooks'
import { errorText, get, send } from '../../../api/client'
import { useResource } from '../../../api/resource'
import { canWrite, session } from '../../../api/session'
import type { McpKey, McpKeyMade, McpServer } from '../../../api/wire/mcp'
import type { RouteProps } from '../../../shell/registry'
import { current, setQuery } from '../../../shell/router'
import { announce } from '../../../ui/announce'
import { ask } from '../../../ui/ask'
import { Button, type ButtonProps } from '../../../ui/Button'
import { Dialog } from '../../../ui/Dialog'
import { Field } from '../../../ui/Field'
import { Loaded } from '../../../ui/Loaded'
import { copy } from '../../../ui/LogView'
import { NavTabs } from '../../../ui/NavTabs'
import { Section } from '../../../ui/Section'
import { Segmented } from '../../../ui/Segmented'
import { Status } from '../../../ui/Status'
import { StatusGlyph } from '../../../ui/StatusGlyph'
import { TextInput } from '../../../ui/TextInput'
import { toast } from '../../../ui/toast'
import { ago } from '../machines/model'
import { type Client, clients } from './clients'

// The value of a new key. Only this module keeps it, until the user leaves the section or reloads.
const made = signal<McpKeyMade | undefined>(undefined)
effect(() => {
  if (!current.value.path.startsWith('settings/mcp')) made.value = undefined
})

export function Mcp({ params, query }: RouteProps) {
  const server = useResource('settings:mcp', (signal) => get<McpServer>('/v1/mcp-keys', { signal }), [
    'kind/device.*',
    'state/group',
  ])
  return (
    <Loaded of={server}>
      {(data) => <Body data={data} client={params.rest} query={query} reload={() => server.reload()} />}
    </Loaded>
  )
}

type Props = {
  data: McpServer
  client: string | undefined
  query: URLSearchParams
  reload(): Promise<void>
}

function Body({ data, client, query, reload }: Props) {
  const net = !!data.url && query.get('from') !== 'machine'
  const url = (net && data.url) || data.localUrl
  const value = made.value
  const list = clients({ url, net, ...(value && { key: value.key }) })
  const s = session.value
  const member = !!s && s.machine !== s.home

  return (
    <div class="mcp">
      <Section title="Server">
        <div class="fm">
          <Line label="State" help={`${data.tools} tools`}>
            <Status state="pass">Runs</Status>
          </Line>
          {data.url && (
            <Line label="Use it from">
              <Segmented
                label="Use it from"
                value={net ? 'net' : 'machine'}
                options={[
                  { value: 'net', label: 'All my machines' },
                  { value: 'machine', label: 'This machine only' },
                ]}
                onChange={(v) => setQuery({ from: v === 'machine' ? v : undefined })}
              />
            </Line>
          )}
          <Line
            label="Address"
            help={
              net
                ? 'Each machine of your tailnet can use it. It needs a key.'
                : `${data.url || member ? '' : 'Tailscale is not on. '}Only programs on this machine can use it. It needs no key.${member ? ` For your other machines, open this page on ${s.home}.` : ''}`
            }
          >
            <span class="addr">
              <code>{url}</code>
              <Copy text={url} label="Copy the address" />
            </span>
          </Line>
          {net && <Keys keys={data.keys} reload={reload} />}
        </div>
      </Section>
      <Setup list={list} client={client} query={query} />
      <Section title="Good to know">
        <ul class="know">
          <li>
            {net
              ? 'A client with a key can read your work and change tickets, pull requests and CI runs. It cannot change settings, accounts or agents, run a vendor command, or answer a question for you.'
              : 'An agent gets the same rights as with the oversire command. It cannot do what only you can do.'}
          </li>
          <li>
            An agent with a terminal can use the oversire command, with no setup. The MCP tools use tokens in
            each chat.
          </li>
          <li>claude.ai and ChatGPT run on the internet, so they cannot reach this address.</li>
        </ul>
      </Section>
    </div>
  )
}

// The rows of the access keys: the new key, then each key.
function Keys({ keys, reload }: { keys: McpKey[]; reload(): Promise<void> }) {
  const [dialog, setDialog] = useState(false)
  // A new or a removed key takes the focused button away. The button of the Key row then takes the focus.
  const [changes, setChanges] = useState(0)
  const keyButton = useRef<HTMLButtonElement>(null)
  useLayoutEffect(() => {
    if (changes) keyButton.current?.focus()
  }, [changes])
  const value = made.value

  const remove = async ({ name }: McpKey) => {
    const yes = await ask({
      title: `Remove the key of ${name}?`,
      body: 'A client that uses this key stops at once.',
      yes: 'Remove',
      risk: true,
    })
    if (!yes) return
    try {
      await send('DELETE', `/v1/mcp-keys/${encodeURIComponent(name)}`)
      if (made.value?.name === name) made.value = undefined
      announce(`The key ${name} is removed`)
      await reload()
      setChanges((n) => n + 1)
    } catch (err) {
      toast({ title: 'Not removed', body: errorText(err), state: 'fail' })
      await reload()
    }
  }

  return (
    <>
      <Line
        label="Key"
        help={
          value
            ? 'Copy it now. OverSire shows it one time. The steps below have it.'
            : 'Make one key for each machine. The steps below then show it.'
        }
      >
        {value ? (
          <span class="addr">
            <code>{value.key}</code>
            <Copy ref={keyButton} text={value.key} label="Copy the key" />
          </span>
        ) : (
          canWrite.value && (
            <Button ref={keyButton} small kind="main" onClick={() => setDialog(true)}>
              Make a key
            </Button>
          )
        )}
      </Line>
      {keys.map((k) => (
        <Line
          key={k.name}
          label={k.name}
          help={`Made ${day(k.madeAt)}, ${k.lastUsed ? `used ${ago(k.lastUsed, Date.now())}` : 'never used'}`}
        >
          {canWrite.value && (
            <Button
              small
              kind="risk"
              aria-label={`Remove the key of ${k.name}`}
              onClick={() => void remove(k)}
            >
              Remove
            </Button>
          )}
        </Line>
      ))}
      {dialog && (
        <NewKey
          onClose={() => setDialog(false)}
          onMade={async (key) => {
            made.value = key
            setDialog(false)
            setChanges((n) => n + 1)
            await reload()
          }}
        />
      )}
    </>
  )
}

function Setup({
  list,
  client,
  query,
}: {
  list: Client[]
  client: string | undefined
  query: URLSearchParams
}) {
  const shown = list.find((c) => c.id === client) ?? (list[0] as Client)
  const search = query.size ? `?${query}` : ''
  return (
    <Section title="Set up a client">
      <div class="clients">
        <NavTabs
          label="Clients"
          // The tab of the client that shows has the address of this view, also with no client in it.
          tabs={list.map((c) => ({
            to: (c === shown ? current.value.path : `settings/mcp/${c.id}`) + search,
            label: c.label,
          }))}
        />
      </div>
      {shown.info && <p class="m info-w">{shown.info}</p>}
      <ol class="steps">
        {shown.steps.map((step, i) => (
          <li key={`${shown.id}:${step.text}`}>
            <p>{step.text}</p>
            {step.code && <Code text={step.code} label={`Copy step ${i + 1}`} />}
          </li>
        ))}
      </ol>
      {shown.hand && (
        <div class="hand">
          <p class="m">Or add this by hand to {shown.hand.file}:</p>
          <Code text={shown.hand.code} label="Copy the text for the file" />
        </div>
      )}
      {shown.warn && (
        <p class="s f note-w">
          <StatusGlyph state="warn" label="Warning" />
          <span>{shown.warn}</span>
        </p>
      )}
    </Section>
  )
}

const day = (date: string) => new Date(date).toLocaleDateString('en-GB', { day: 'numeric', month: 'short' })

function Line({ label, help, children }: { label: string; help?: string; children: ComponentChildren }) {
  return (
    <div class="fr">
      <div class="grow">
        <span class="gen-label">{label}</span>
        {help && <p class="s m">{help}</p>}
      </div>
      {children}
    </div>
  )
}

function Copy({ text, label, ...rest }: ButtonProps & { text: string; label: string }) {
  const run = async (button: HTMLButtonElement) => {
    try {
      await copy(text)
      announce('Copied')
    } catch (err) {
      toast({ title: 'Not copied', body: errorText(err), state: 'fail' })
    }
    button.focus() // the copy on plain HTTP takes the focus
  }
  return (
    <Button {...rest} small aria-label={label} onClick={(e) => void run(e.currentTarget)}>
      Copy
    </Button>
  )
}

function Code({ text, label }: { text: string; label: string }) {
  return (
    <div class="codeb">
      {/* biome-ignore lint/a11y/noNoninteractiveTabindex: a keyboard user must be able to scroll the code */}
      <pre tabIndex={0}>
        <code>{text}</code>
      </pre>
      <Copy text={text} label={label} />
    </div>
  )
}

function NewKey({ onClose, onMade }: { onClose(): void; onMade(key: McpKeyMade): Promise<void> }) {
  const [name, setName] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const make = async () => {
    setBusy(true)
    try {
      await onMade(await send<McpKeyMade>('POST', '/v1/mcp-keys', { name: name.trim() }))
    } catch (err) {
      setError(errorText(err))
      setBusy(false)
    }
  }
  return (
    <Dialog title="Make a key" onClose={onClose} width={420}>
      <form
        class="secret"
        onSubmit={(e) => {
          e.preventDefault()
          void make()
        }}
      >
        <Field
          label="Name"
          hint="The machine or the client that uses the key, for example mba."
          error={error}
        >
          <TextInput
            value={name}
            required
            autoFocus
            autocomplete="off"
            maxLength={40}
            onInput={(e) => setName(e.currentTarget.value)}
          />
        </Field>
        <div class="f end">
          <Button kind="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" kind="main" disabled={busy}>
            Make the key
          </Button>
        </div>
      </form>
    </Dialog>
  )
}
