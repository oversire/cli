// The diff of one file: the changed lines with their numbers, signs and code colors.
import type { ComponentChildren } from 'preact'
import { useEffect, useId, useMemo, useRef, useState } from 'preact/hooks'
import type { DiffLine, FileDiff, ReviewComment, ReviewFile } from '../../api/wire/review'
import { type Command, useKeys } from '../../shell/registry'
import { setQuery } from '../../shell/router'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { IconButton } from '../../ui/IconButton'
import { Loaded } from '../../ui/Loaded'
import { loadHighlighter } from '../../ui/Markdown'
import type { Highlighter } from '../../ui/markdownRenderer'
import { listKeys } from '../../ui/roving'
import { type ReviewClient, useDiff } from './api'
import {
  anchorOf,
  atLine,
  changeStarts,
  commentsAt,
  flatLines,
  hiddenComments,
  inPick,
  lineSide,
  linesLabel,
  notePick,
  numberOn,
  type Pick,
  pickLine,
  placeLabel,
  stepChange,
} from './model'
import { Note, Writer } from './notes'
import { ArborLink, Counts } from './parts'
import { colorLines, type Part } from './syntax'

const SIGNS = { ctx: '', add: '+', del: '−' }
const KINDS = { ctx: '', add: 'added ', del: 'removed ' }

const lineOf = (target: EventTarget | null): number | undefined => {
  const at = (target as HTMLElement | null)?.dataset?.at
  return at === undefined ? undefined : Number(at)
}

let loaded: Highlighter | undefined

// The colors come after the text. With no highlight.js, the text stays as it is.
function useColors(diff: FileDiff | undefined, path: string): Map<DiffLine, Part[]> | undefined {
  const [hljs, setHljs] = useState(loaded)
  useEffect(() => {
    if (hljs) return
    const done = (h: Highlighter | undefined) => {
      loaded = h
      setHljs(h)
    }
    loadHighlighter().then(done, () => {})
  }, [])
  return useMemo(() => hljs && diff && colorLines(hljs, diff, path), [hljs, diff, path])
}

type LineProps = {
  line: DiffLine
  parts: Part[] | undefined // the colored text
  at: number // the index of the line in the file
  id: string
  tabbed: boolean
  picked: boolean
  verb: string
  onPick(shift: boolean, byKey: boolean): void
  onFocus(): void
}

function Line({ line, parts, at, id, tabbed, picked, verb, onPick, onFocus }: LineProps) {
  const number = numberOn(line, lineSide(line))
  // The same nodes for the same text: a key in a note does not draw all lines again.
  const code = useMemo(
    () =>
      parts?.map((p, i) =>
        p.look ? (
          <span key={i} class={p.look}>
            {p.text}
          </span>
        ) : (
          p.text
        ),
      ) ?? line.text,
    [parts, line],
  )
  return (
    <div class={`rv-ln ${line.kind}${picked ? ' picked' : ''}`}>
      <button
        type="button"
        class="rv-gut"
        data-at={at}
        tabIndex={tabbed ? 0 : -1}
        aria-label={`${verb} ${KINDS[line.kind]}line ${number}${picked ? ', selected' : ''}`}
        aria-describedby={id}
        onClick={(e) => onPick(e.shiftKey, e.detail === 0)}
        onFocus={onFocus}
      >
        <span>{line.old}</span>
        <span>{line.new}</span>
        <span>{SIGNS[line.kind]}</span>
      </button>
      <code id={id}>{code}</code>
    </div>
  )
}

type LinesProps = {
  diff: FileDiff
  colors: Map<DiffLine, Part[]> | undefined
  pick: Pick | undefined
  verb: string // what a click on a line does
  onPick(line: DiffLine, shift: boolean, byKey: boolean): void
  onExtend(pick: Pick): void
  under(line: DiffLine): ComponentChildren // the notes of a line
}

function Lines({ diff, colors, pick, verb, onPick, onExtend, under }: LinesProps) {
  const uid = useId()
  const lines = flatLines(diff)
  const [focus, setFocus] = useState<number>()
  const tabbed = Math.min(focus ?? changeStarts(diff.hunks)[0] ?? 0, lines.length - 1)
  // The arrows move between the lines. With Shift, they extend the selection.
  const onKeyDown = (e: KeyboardEvent & { currentTarget: HTMLElement }) => {
    const from = lines[lineOf(e.target) ?? -1]
    if (!from) return
    listKeys(e, [...e.currentTarget.querySelectorAll<HTMLElement>('[data-at]')])
    const to = lines[lineOf(document.activeElement) ?? -1]
    if (!e.shiftKey || !e.defaultPrevented || !to) return
    const anchored = inPick(pick, from) ? pick : pickLine(undefined, from, false)
    onExtend(pickLine(anchored, to, true))
  }
  let next = 0
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the keys come from the line buttons
    <div class="rv-code" onKeyDown={onKeyDown}>
      {diff.hunks.map((h) => {
        const start = next
        next += h.lines.length
        return (
          <div key={start}>
            <div class="rv-hunk">{h.header}</div>
            {h.lines.map((line, i) => (
              <div key={start + i}>
                <Line
                  line={line}
                  parts={colors?.get(line)}
                  at={start + i}
                  id={`${uid}-${start + i}`}
                  tabbed={start + i === tabbed}
                  picked={inPick(pick, line)}
                  verb={verb}
                  onPick={(shift, byKey) => onPick(line, shift, byKey)}
                  onFocus={() => setFocus(start + i)}
                />
                {under(line)}
              </div>
            ))}
          </div>
        )
      })}
    </div>
  )
}

// The selected lines of a file, and the note that the user writes on them.
export type Draft = { pick: Pick; text: string; open: boolean }

// 1 and -1: the first or the last change. 0: the name of the file.
export type Landing = 1 | -1 | 0

type Props = {
  reviewKey: string // the review that holds the file
  file: ReviewFile
  machine: string | undefined
  link: string | undefined // Arbor
  whole: boolean // all lines of the file
  full: boolean // the changes fill the window
  land: { current: Landing | undefined } // where the focus goes when the file opens
  onStep(by: 1 | -1): void // to the next file
  onViewed: ((viewed: boolean) => void) | undefined
  comments: ReviewComment[] // of this file
  client: ReviewClient | undefined // none: the page only reads
  draft: Draft | undefined
  setDraft(draft: Draft | undefined): void
}

// The place of "Open in Arbor": the picked line, else the first change.
function arborURL(url: string, diff: FileDiff | undefined, pick: Pick | undefined): string {
  if (!diff || diff.binary) return url
  if (pick) return atLine(url, pick.side, Math.min(pick.start, pick.end))
  const first = flatLines(diff)[changeStarts(diff.hunks)[0] ?? -1]
  if (!first) return url
  const side = lineSide(first)
  return atLine(url, side, numberOn(first, side) ?? 1)
}

export function DiffView(props: Props) {
  const { reviewKey, file, machine, link, whole, full, land, onStep, onViewed } = props
  const { comments, client, draft, setDraft } = props
  const pick = draft?.pick
  const wantsFocus = useRef(false) // the next note field takes the focus
  const diff = useDiff(reviewKey, machine, file, whole)
  const data = diff.data.value
  const colors = useColors(data, file.path)
  const box = useRef<HTMLElement>(null)
  const last = useRef<number | undefined>(undefined)
  const read = file.viewed && !file.viewedStale

  const focusLine = (at: number) => {
    const el = box.current?.querySelector<HTMLElement>(`[data-at="${at}"]`)
    el?.focus({ preventScroll: true })
    el?.scrollIntoView({ block: 'center' })
    last.current = at
  }

  const move = (by: 1 | -1) => {
    const d = diff.data.peek()
    if (!d) return
    const here = box.current?.contains(document.activeElement) ? lineOf(document.activeElement) : undefined
    const next = stepChange(changeStarts(d.hunks), here ?? last.current, by)
    if (next === undefined) onStep(by)
    else focusLine(next)
  }

  // A step from another file lands on a change of this one, else on its name.
  useEffect(() => {
    const by = land.current
    if (by === undefined || !data) return
    land.current = undefined
    const at = by ? stepChange(changeStarts(data.hunks), undefined, by) : undefined
    if (at === undefined) box.current?.querySelector<HTMLElement>('h2')?.focus()
    else focusLine(at)
  }, [data])

  const select = (next: Pick, open: boolean) => setDraft({ pick: next, text: draft?.text ?? '', open })
  const openNote = (next: Pick) => {
    wantsFocus.current = true
    select(next, true)
  }
  const onPick = (line: DiffLine, shift: boolean, byKey: boolean) => {
    // Enter on a selected line keeps the selection.
    const next = byKey && !shift && pick && inPick(pick, line) ? pick : pickLine(pick, line, shift)
    if (client) openNote(next)
    else select(next, false)
  }

  // "c": a note on the line with the focus, else on the selection, else on the first change.
  const note = () => {
    const d = diff.data.peek()
    if (!d || !client) return
    const here = box.current?.contains(document.activeElement) ? lineOf(document.activeElement) : undefined
    const next = notePick(d, pick, here)
    if (next) openNote(next)
  }

  // Gives the focus back to the last line of the selection, and ends the draft.
  const endDraft = () => {
    const d = diff.data.peek()
    if (d && pick) {
      const end = Math.max(pick.start, pick.end)
      const at = flatLines(d).findIndex((l) => numberOn(l, pick.side) === end)
      box.current?.querySelector<HTMLElement>(`[data-at="${at}"]`)?.focus()
    }
    setDraft(undefined)
  }

  const writer = (line: DiffLine) => {
    if (!client || !draft?.open) return null
    if (numberOn(line, draft.pick.side) !== Math.max(draft.pick.start, draft.pick.end)) return null
    const anchor = anchorOf(file.repo, file.path, draft.pick)
    return (
      <Writer
        label={`Note on ${linesLabel(anchor)}`}
        yes="Add note"
        focus={wantsFocus}
        text={draft.text}
        onText={(text) => setDraft({ ...draft, text })}
        cancel={endDraft}
        save={async () => {
          await client.addNote(reviewKey, { kind: 'code', anchor, text: draft.text })
          announce('The note is added')
          endDraft()
        }}
      />
    )
  }

  const under = (line: DiffLine) => (
    <>
      {commentsAt(comments, line).map((c) => (
        <Note key={c.id} note={c} client={client} />
      ))}
      {writer(line)}
    </>
  )

  const act = useRef({ move, note, onViewed, read })
  act.current = { move, note, onViewed, read }
  const commands = useMemo<Command[]>(
    () => [
      { id: 'review.next', title: 'Next change', keys: 'n', run: () => act.current.move(1) },
      { id: 'review.previous', title: 'Previous change', keys: 'p', run: () => act.current.move(-1) },
      { id: 'review.note', title: 'Write a note', keys: 'c', run: () => act.current.note() },
      {
        id: 'review.viewed',
        title: 'Mark the file as read',
        keys: 'v',
        run: () => {
          const { onViewed, read } = act.current
          if (!onViewed) return
          onViewed(!read)
          announce(read ? 'The file is not read' : 'The file is read')
        },
      },
    ],
    [],
  )
  useKeys(commands)

  return (
    <section class="rv-diff" ref={box} aria-label={file.path}>
      <div class="rv-fh">
        <h2 tabIndex={-1} title={file.path}>
          {file.oldPath && `${file.oldPath} → `}
          {file.path}
        </h2>
        <Counts file={file} />
        <span class="grow" />
        {onViewed && (
          <Button small aria-pressed={read} onClick={() => onViewed(!read)}>
            Mark as read
          </Button>
        )}
        <Button small aria-pressed={whole} onClick={() => setQuery({ whole: whole ? undefined : '1' })}>
          Show the full file
        </Button>
        {link && <ArborLink url={arborURL(link, data, pick)} label="Open in Arbor" />}
        <IconButton
          small
          icon={full ? 'min' : 'max'}
          label={full ? 'Leave the full window (Esc)' : 'Fill the window (F)'}
          aria-pressed={full}
          onClick={() => setQuery({ full: full ? undefined : '1' })}
        />
      </div>
      <div class="rv-body">
        <Loaded of={diff}>
          {(d) => (
            <>
              {d.binary && (
                <p class="note">This file is binary. The page shows no lines. Open it in Arbor.</p>
              )}
              {d.truncated && (
                <p class="note">The diff is too long. The page shows a part of it. Open the file in Arbor.</p>
              )}
              {!d.binary && d.hunks.length === 0 && <p class="empty">No changed lines.</p>}
              {hiddenComments(comments, flatLines(d)).map((c) => (
                <Note key={c.id} note={c} client={client} place={<span>{placeLabel(c)}</span>} />
              ))}
              <Lines
                diff={d}
                colors={colors}
                pick={pick}
                verb={client ? 'Add a note on' : 'Select'}
                onPick={onPick}
                onExtend={(next) => select(next, draft?.open ?? false)}
                under={under}
              />
            </>
          )}
        </Loaded>
      </div>
    </section>
  )
}
