import { signal } from '@preact/signals'
import type { ComponentChildren } from 'preact'
import { useRef, useState } from 'preact/hooks'
import { ApiError } from '../../api/client'
import type { Resource } from '../../api/resource'
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { Avatar } from '../../ui/Avatar'
import { announce } from '../../ui/announce'
import { ask } from '../../ui/ask'
import { Bar } from '../../ui/Bar'
import { Boundary } from '../../ui/Boundary'
import { Box } from '../../ui/Box'
import { Button } from '../../ui/Button'
import { HBars, StackedBars } from '../../ui/Charts'
import { Checkbox } from '../../ui/Checkbox'
import { Chips } from '../../ui/Chips'
import { Count } from '../../ui/Count'
import { Dialog } from '../../ui/Dialog'
import { Facts } from '../../ui/Facts'
import { Field } from '../../ui/Field'
import { FileLink } from '../../ui/FileLink'
import { ICON_NAMES, Icon } from '../../ui/Icon'
import { IconButton } from '../../ui/IconButton'
import { Kbd } from '../../ui/Kbd'
import { Lane } from '../../ui/Lane'
import { Link } from '../../ui/Link'
import { LinkButton } from '../../ui/LinkButton'
import { Loaded } from '../../ui/Loaded'
import { LogView } from '../../ui/LogView'
import type { LogLine } from '../../ui/log'
import { Markdown } from '../../ui/Markdown'
import { Menu, type MenuItem } from '../../ui/Menu'
import { NavTabs } from '../../ui/NavTabs'
import { OpenIn } from '../../ui/OpenIn'
import { Options } from '../../ui/Options'
import { PageHead } from '../../ui/PageHead'
import { Pane } from '../../ui/Pane'
import { ProjectMark } from '../../ui/ProjectMark'
import { Row, Rows } from '../../ui/Rows'
import { Section } from '../../ui/Section'
import { Segmented } from '../../ui/Segmented'
import { Select } from '../../ui/Select'
import { Slots } from '../../ui/Slots'
import { StaleNote } from '../../ui/StaleNote'
import { Status } from '../../ui/Status'
import { STATE_WORDS, StatusGlyph, type StatusKind } from '../../ui/StatusGlyph'
import { Strip } from '../../ui/Strip'
import { Switch } from '../../ui/Switch'
import type { StripBlock } from '../../ui/stripLayout'
import { Table } from '../../ui/Table'
import { Tag } from '../../ui/Tag'
import { TextArea } from '../../ui/TextArea'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import './catalog.css'

// Each shared part with fixed example data, in a light and a dark column.

const STATES = Object.keys(STATE_WORDS) as StatusKind[]
const MIN = 60_000
const start = Date.now()

const loaded = (data?: string, error?: string): Resource<string> => ({
  data: signal(data),
  error: signal(error ? new ApiError(0, error) : undefined),
  loading: signal(false),
  reload: async () => announce('Reload'),
  use: () => () => {},
})
const RESOURCES = [
  loaded(),
  loaded(undefined, 'The daemon gave no answer.'),
  loaded('The data of the resource.', 'The last read failed.'),
  loaded(''),
]

const MENU: MenuItem[] = [
  { label: 'Open', icon: 'right', keys: '↵', run: () => toast({ title: 'Open' }) },
  { label: 'Copy the link', icon: 'link', run: () => toast({ title: 'The link is copied', state: 'pass' }) },
  { label: 'Not possible now', disabled: true, run: () => {} },
  'separator',
  { label: 'Remove', icon: 'x', risk: true, run: () => toast({ title: 'Removed', state: 'warn' }) },
]

// The live strip shows the last minute or two, so the blocks are short.
const block = (
  id: string,
  lane: string,
  from: number,
  to: number | undefined,
  state: StatusKind,
): StripBlock => ({
  id,
  lane,
  start: start - from * 1000,
  end: to === undefined ? undefined : start - to * 1000,
  usualEnd: state === 'run' ? start + 20_000 : undefined,
  state,
  label: `DEMO-${id}`,
})
const BLOCKS = [
  block('11', 'mbp', 75, 50, 'pass'),
  block('12', 'mbp', 45, undefined, 'run'),
  block('13', 'mini', 70, 40, 'fail'),
  block('14', 'mini', 35, undefined, 'you'),
  block('15', 'linux', 300, 30, 'warn'),
  block('16', 'linux', 25, undefined, 'wait'),
]
const LANES = [
  { id: 'mbp', label: 'mbp' },
  { id: 'mini', label: 'mini' },
  { id: 'linux', label: 'linux-box' },
]

const KINDS = ['cmd', undefined, undefined, 'ok', undefined, 'note', 'err', 'ask'] as const
const logLine = (i: number): LogLine => {
  const kind = KINDS[i % KINDS.length]
  return {
    id: `l${i}`,
    time: start - (3000 - i) * 1000,
    text: `${kind === 'cmd' ? '$ ' : ''}step ${i}: ${kind === 'err' ? 'the test failed' : 'the work goes on'}`,
    kind,
    unit: i % 3 ? 'test' : 'build',
  }
}
const LOG = Array.from({ length: 2500 }, (_, i) => logLine(i))

const SAMPLE = `## Plan

The daemon **reads** the vendor and [writes](https://example.com) the events. Raw HTML stays text: <b>no</b>.

| Part | State |
| --- | --- |
| Rows | Done |

- [x] A task that is done
- [ ] A task that is open

\`\`\`ts
const port: number = 7690 // the daemon
\`\`\`

![A picture of the board](board.png)

\`\`\`mermaid
flowchart LR
  V[Vendor] --> D[Daemon] --> B[Browser]
\`\`\`

## Technical plan

### Changes

- \`web/src/ui/Rows.tsx\`
- \`web/src/ui/Menu.tsx\`

### Tests

- \`web/src/ui/roving.test.ts\`
`

function Buttons() {
  return (
    <Section title="Buttons and links">
      <div class="f wrap">
        <Button>Default</Button>
        <Button kind="main" icon="plus">
          Main
        </Button>
        <Button kind="ghost">Ghost</Button>
        <Button kind="risk">Risk</Button>
        <Button small>Small</Button>
        <Button disabled>Disabled</Button>
        <IconButton icon="more" label="More" />
        <LinkButton to="catalog">Link button</LinkButton>
        <Link to="catalog">Link</Link>
        <FileLink name="tracker.pdf" url="https://example.com/tracker.pdf" />
        <FileLink name="home.pdf" url="/v1/item-files/none?key=CAT-1" />
        <Kbd>Mod+K</Kbd>
        <OpenIn target={{ logs: true }} />
      </div>
      <div class="f wrap">
        <Button class="focused">Forced focus</Button>
        <TextInput class="focused" aria-label="Forced focus" value="Forced focus" readOnly />
      </div>
      <div class="f wrap">
        {ICON_NAMES.map((name) => (
          <span key={name} title={name}>
            <Icon name={name} />
          </span>
        ))}
      </div>
    </Section>
  )
}

function States() {
  return (
    <Section title="States" count={STATES.length}>
      <div class="f wrap">
        {STATES.map((s) => (
          <Status key={s} state={s}>
            {STATE_WORDS[s]}
          </Status>
        ))}
      </div>
      <div class="f wrap">
        {STATES.map((s) => (
          <StatusGlyph key={s} state={s} label={STATE_WORDS[s]} />
        ))}
      </div>
      <StaleNote onRead={() => toast({ title: 'Read again' })} />
      {RESOURCES.map((r, i) => (
        <Loaded key={i} of={r} empty={(text) => (text ? undefined : 'There is nothing to show.')}>
          {(text) => <p>{text}</p>}
        </Loaded>
      ))}
    </Section>
  )
}

function Overlays() {
  const [open, setOpen] = useState(false)
  const confirm = async () => {
    const yes = await ask({
      title: 'Remove the item?',
      body: 'This is an example.',
      yes: 'Remove',
      risk: true,
    })
    toast({ title: yes ? 'Removed' : 'Not removed' })
  }
  return (
    <Section title="Layers">
      <div class="f wrap">
        <Button onClick={() => setOpen(true)}>Dialog</Button>
        <Button onClick={() => void confirm()}>Question</Button>
        <Button
          onClick={() =>
            toast({
              title: 'A run waits',
              body: 'DEMO-14 needs an answer.',
              state: 'you',
              actions: [{ label: 'Open', run: () => announce('Open') }],
            })
          }
        >
          Toast
        </Button>
        <Menu trigger={<Button icon="down">Menu</Button>} items={MENU} />
      </div>
      {open && (
        <Dialog title="A dialog" onClose={() => setOpen(false)}>
          <Field label="Name">
            <TextInput value="Example" />
          </Field>
          <div class="f end">
            <Button kind="main" onClick={() => setOpen(false)}>
              Close
            </Button>
          </div>
        </Dialog>
      )}
    </Section>
  )
}

const DEMO = [
  { id: '11', state: 'run', title: 'Read the events of the vendor', sub: 'Runs on mbp for 5 min' },
  { id: '12', state: 'you', title: 'Answer the question of the agent' },
  { id: '13', state: 'fail', title: 'Fix the build' },
  { id: '14', state: 'queue', title: 'Write the docs' },
] as const

function Lists({ scheme }: { scheme: string }) {
  const [gone, setGone] = useState<string[]>([])
  const [selected, setSelected] = useState<string[]>([])
  const rows = DEMO.filter((d) => !gone.includes(d.id))
  return (
    <>
      <NavTabs
        label={`Example tabs, ${scheme}`}
        tabs={[
          { to: 'catalog', label: 'All', count: 4 },
          { to: 'catalog?tab=you', label: 'Needs you', count: 1, state: 'you' },
          { to: 'catalog?tab=failed', label: 'Failed', state: 'fail' },
        ]}
      />
      <Section
        title="Rows"
        count={rows.length}
        end={
          <Button small kind="ghost" onClick={() => setGone([])}>
            Reset
          </Button>
        }
      >
        <Rows label={`Example rows, ${scheme}`}>
          {rows.map((d) => (
            <Row
              key={d.id}
              id={`${scheme}:${d.id}`}
              to="catalog"
              title={d.title}
              state={d.state}
              k={`DEMO-${d.id}`}
              sub={'sub' in d ? d.sub : undefined}
              selected={selected.includes(d.id)}
              onSelect={(on) => setSelected(on ? [...selected, d.id] : selected.filter((v) => v !== d.id))}
              actions={
                <>
                  <IconButton
                    small
                    icon="x"
                    label="Remove the row"
                    onClick={() => setGone([...gone, d.id])}
                  />
                  <Menu trigger={<IconButton small icon="more" label="Actions" />} items={MENU} />
                </>
              }
              end={<Avatar name="Ada Lovelace" />}
            />
          ))}
        </Rows>
      </Section>
      <Section title="Rows with columns">
        <Rows label={`Example columns, ${scheme}`} cols="item">
          {rows.map((d) => (
            <Row
              key={d.id}
              id={`${scheme}:cols:${d.id}`}
              to="catalog"
              title={d.title}
              state={d.state}
              k={`DEMO-${d.id}`}
              actions={<IconButton small icon="more" label="Actions" />}
              cells={[<Tag>1 of 3</Tag>, 'High', <span class="age fact">2d</span>]}
            />
          ))}
        </Rows>
      </Section>
      <Section title="Table">
        <Table
          label={`Example table, ${scheme}`}
          rows={rows}
          rowKey={(d) => String(d.id)}
          sort={{ by: 'name', down: false }}
          columns={[
            {
              id: 'name',
              label: 'Name',
              sortable: true,
              look: 'main',
              cell: (d) => (
                <button type="button" class="lk" data-fid={`${scheme}:table:${d.id}`}>
                  {d.title}
                </button>
              ),
            },
            { id: 'key', label: 'Ticket', width: 110, cell: (d) => `DEMO-${d.id}` },
          ]}
        />
      </Section>
      <Section title="Pane">
        <div class="cat-pane">
          <Pane>
            {rows.map((d) => (
              <p key={d.id}>{d.title}</p>
            ))}
          </Pane>
        </div>
      </Section>
    </>
  )
}

const CHOICES = [
  { value: 'mine', label: 'Mine' },
  { value: 'all', label: 'All', hint: 'The work of each person' },
  { value: 'done', label: 'Done' },
]

function Forms() {
  const [one, setOne] = useState('mine')
  const [some, setSome] = useState(['mine'])
  const [on, setOn] = useState(true)
  return (
    <Section title="Forms">
      <Field label="Title" hint="One line.">
        <TextInput value="An example" />
      </Field>
      <Field label="Port" error="Use a number from 1 to 65535.">
        <TextInput value="port" />
      </Field>
      <Field label="Text">
        <TextArea rows={3} value="A longer text." />
      </Field>
      <Field label="Show">
        <Select options={CHOICES} value={one} onChange={(e) => setOne(e.currentTarget.value)} />
      </Field>
      <Checkbox label="Send a notice" checked={on} onChange={setOn} />
      <Switch label="Follow the run" checked={on} onChange={setOn} />
      <Segmented label="View" options={CHOICES} value={one} onChange={setOne} />
      <Chips label="Filters" options={CHOICES} value={some} onChange={setSome} />
      <Options label="Work" options={CHOICES} value={one} onChange={setOne} />
    </Section>
  )
}

function Marks() {
  const from = start - 60 * MIN
  return (
    <Section title="Small marks">
      <div class="f wrap">
        <Tag>bug</Tag>
        <Tag>web</Tag>
        <Count>12</Count>
        <Avatar name="Claude" />
        <Avatar name="Ada Lovelace" />
        <ProjectMark name="Demo" hue="var(--pur)" />
        <ProjectMark name="Site" hue="var(--sky)" />
        <Slots used={2} total={4} label="2 of 4 slots in use" />
      </div>
      <Bar
        label="7 passed, 2 failed, 1 waits"
        parts={[
          { percent: 70, state: 'pass' },
          { percent: 20, state: 'fail' },
          { percent: 10, state: 'wait' },
        ]}
      />
      <Lane
        label="Works 40 min, waits 10 min"
        from={from}
        to={start}
        spans={[
          { from, to: from + 25 * MIN, kind: 'work' },
          { from: from + 25 * MIN, to: from + 35 * MIN, kind: 'wait' },
          { from: from + 35 * MIN, to: from + 45 * MIN, kind: 'other' },
          { from: from + 45 * MIN, to: from + 60 * MIN, kind: 'work' },
        ]}
      />
      <Box>
        <Facts
          items={[
            { term: 'Machine', value: 'mbp' },
            { term: 'State', value: <Status state="run">Runs</Status> },
          ]}
        />
      </Box>
    </Section>
  )
}

function Live({ scheme }: { scheme: string }) {
  const [selected, setSelected] = useState<string>()
  const [lines, setLines] = useState(LOG)
  const [unit, setUnit] = useState<string>()
  const add = () =>
    setLines((all) => [...all, ...[0, 1, 2].map((i) => ({ ...logLine(all.length + i), time: Date.now() }))])
  return (
    <>
      <Section title="Charts">
        <StackedBars
          title={`Example tokens, ${scheme}`}
          series={['Plan', 'Work', 'Spec check', 'Review', 'Other', 'No phase'].map((name, i) => ({
            name,
            color: `var(--s${i === 5 ? 0 : i + 1})`,
            pattern: i,
          }))}
          days={[25, 26, 27, 28].map((n) => ({
            key: `${n}`,
            label: `${n} Dec`,
            parts: [n - 20, 40 - n, 3, 4, 2, 1],
          }))}
          format={(v) => `${v}M`}
        />
        <HBars
          label={`Example rows, ${scheme}`}
          rows={[
            { key: 'a', label: 'oversire', value: 7, text: '7M' },
            { key: 'b', label: 'trebi', value: 4, text: '4M' },
          ]}
        />
      </Section>
      <Section title="Strip">
        <Strip
          label={`Example runs, ${scheme}`}
          lanes={LANES}
          blocks={BLOCKS}
          marks={[{ at: start - 55_000, label: 'Merge' }]}
          range="live"
          selected={selected}
          onSelect={setSelected}
          onOpen={(id) => toast({ title: `Open ${id}` })}
        />
      </Section>
      <Section
        title="Log"
        end={
          <>
            <Button small kind="ghost" onClick={() => setUnit('build')}>
              One unit
            </Button>
            <Button small kind="ghost" onClick={add}>
              Add lines
            </Button>
          </>
        }
      >
        <LogView
          label={`Example log, ${scheme}`}
          lines={lines}
          live
          unit={unit}
          onClearUnit={() => setUnit(undefined)}
        />
      </Section>
    </>
  )
}

// It fails one time, so "Try again" draws it.
function Part({ armed }: { armed: { current: boolean }; draw: number }) {
  if (armed.current) {
    armed.current = false
    throw new Error('A test error of the catalog.')
  }
  return <p class="s m">This part works.</p>
}

function Errors() {
  const first = useRef(false)
  const later = useRef(false)
  const [mounted, setMounted] = useState(0)
  const [draw, setDraw] = useState(0)
  return (
    <Section title="Error card">
      <div class="f wrap">
        <Button
          onClick={() => {
            first.current = true
            setMounted(mounted + 1)
          }}
        >
          Throw at the first draw
        </Button>
        <Button
          onClick={() => {
            later.current = true
            setDraw(draw + 1)
          }}
        >
          Throw at a later draw
        </Button>
        <Button
          onClick={() => {
            throw new Error('A test error of a click.')
          }}
        >
          Throw in a click
        </Button>
        <StatusGlyph state="warn" label="Count not available" />
      </div>
      {mounted > 0 && (
        <Boundary key={mounted} part="catalog/first">
          <Part armed={first} draw={mounted} />
        </Boundary>
      )}
      <Boundary part="catalog/later">
        <Part armed={later} draw={draw} />
      </Boundary>
    </Section>
  )
}

function Column({ scheme, children }: { scheme: 'light' | 'dark'; children: ComponentChildren }) {
  return (
    <div class="cat-col" style={{ colorScheme: scheme }}>
      <h2>{scheme === 'light' ? 'Light' : 'Dark'}</h2>
      {children}
    </div>
  )
}

function Catalog() {
  return (
    <div class="pg">
      <PageHead
        title="Parts catalog"
        answer="Each shared part with fixed example data."
        crumb={[{ to: '', label: 'Home' }]}
      />
      <div class="cat">
        {(['light', 'dark'] as const).map((scheme) => (
          <Column key={scheme} scheme={scheme}>
            <Buttons />
            <States />
            <Overlays />
            <Lists scheme={scheme} />
            <Forms />
            <Marks />
            <Live scheme={scheme} />
            <Errors />
            <Section title="Markdown">
              <Markdown text={SAMPLE} />
            </Section>
          </Column>
        ))}
      </div>
    </div>
  )
}

export const area: PageArea = {
  routes: [{ path: 'catalog', view: Catalog }],
  commands: [{ id: 'catalog.open', title: 'Parts catalog', icon: 'art', run: () => navigate('catalog') }],
}
