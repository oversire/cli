// The question form, the send of an answer and the Keep going line.
import { signal } from '@preact/signals'
import { useMemo, useRef, useState } from 'preact/hooks'
import { errorText, send } from '../../api/client'
import { session } from '../../api/session'
import type { DaemonAnswerResult, QuestionRow, QuestionRowItem } from '../../api/wire/daemon'
import { useKeys } from '../../shell/registry'
import { announce } from '../../ui/announce'
import { Button } from '../../ui/Button'
import { Field } from '../../ui/Field'
import { Kbd } from '../../ui/Kbd'
import { TextInput } from '../../ui/TextInput'
import { toast } from '../../ui/toast'
import { questionList, sessionList } from './api'
import { delayed } from './delayed'
import {
  type AnswerItems,
  answerRequest,
  answerResult,
  answers,
  choose,
  keepText,
  type Picks,
  rawID,
  resultMark,
  typed,
} from './questionModel'

// The results of the answers of this tab, by question id.
export const results = signal<Record<string, DaemonAnswerResult>>({})

// A tab can close while the answer goes out, so the request has keepalive.
async function post(q: QuestionRow, items: AnswerItems): Promise<DaemonAnswerResult> {
  const { path, body } = answerRequest(q, items, q.machine === session.value?.machine)
  const res = await fetch(path, {
    method: 'POST',
    keepalive: true,
    headers: { 'Content-Type': 'application/json', 'X-OverSire-CSRF': '1' },
    body: JSON.stringify(body),
  })
  return answerResult(await res.json().catch(() => ({})), res.status)
}

export function answerSoon(q: QuestionRow, items: AnswerItems): void {
  delayed.hold(q.id, async () => {
    const out = await post(q, items).catch(
      (err: unknown): DaemonAnswerResult => ({ result: 'error', message: errorText(err) }),
    )
    results.value = { ...results.peek(), [q.id]: out }
    const mark = resultMark(out)
    if (out.result === 'sent') announce(mark.word)
    else toast({ title: mark.word, state: mark.state })
    await Promise.all([questionList().reload(), sessionList().reload()])
  })
  toast({
    title: `The answer goes to ${q.key ?? 'the agent'} in 5 s`,
    actions: [{ label: 'Undo', run: () => undo(q) }],
  })
}

export function undo(q: QuestionRow): void {
  if (!delayed.undo(q.id)) toast({ title: 'The answer is sent already.' })
}

export function KeepGoing({ q, now }: { q: QuestionRow; now: number }) {
  const text = keepText(q.keepGoing, now)
  if (!text) return null
  const hold = async () => {
    try {
      const path = `/v1/questions/${encodeURIComponent(rawID(q.id))}/hold` as const
      await send('POST', path, {}, { query: { machine: q.machine } })
    } catch (err) {
      toast({ title: errorText(err), state: 'fail' })
    }
    await questionList().reload()
  }
  return (
    <p class="f sq-wrap m">
      <span class="grow">{text}</span>
      {q.keepGoing?.state === 'planned' && (
        <Button small onClick={() => void hold()}>
          Wait for me
        </Button>
      )}
    </p>
  )
}

// A permission prompt has two buttons that send. Each other question has a form.
const isPrompt = (q: QuestionRow) => q.items.length === 1 && q.items[0]?.kind === 'approve'

export function QuestionForm({ q }: { q: QuestionRow }) {
  const [picks, setPicks] = useState<Picks>({})
  const form = useRef<HTMLFormElement>(null)
  const ready = answers(q.items, picks)

  // The keys 1 to 9 pick in the item with the focus, else in the first item with no answer.
  const pickNth = (n: number, at?: number) => {
    const i =
      at ??
      Math.max(
        0,
        q.items.findIndex((item) => !picks[item.id]),
      )
    const item = q.items[i]
    const option = item?.options[n]
    if (!item || option === undefined) return
    form.current?.querySelector<HTMLElement>(`[data-pick="${i}-${n}"]`)?.focus()
    // Enter on the focused button of a prompt sends it.
    if (!isPrompt(q)) setPicks((old) => choose(old, item, option))
  }
  const latest = useRef(pickNth)
  latest.current = pickNth
  useKeys(
    useMemo(
      () =>
        Array.from({ length: 9 }, (_, n) => ({
          id: `needs.pick${n + 1}`,
          title: `Pick option ${n + 1}`,
          keys: `${n + 1}`,
          run: () => latest.current(n),
        })),
      [],
    ),
  )
  const onKeyDown = (e: KeyboardEvent) => {
    const target = e.target as HTMLInputElement
    if (!/^[1-9]$/.test(e.key) || target.type === 'text' || e.ctrlKey || e.metaKey || e.altKey) return
    e.preventDefault()
    const at = target.closest<HTMLElement>('fieldset')?.dataset.item
    pickNth(Number(e.key) - 1, at === undefined ? undefined : Number(at))
  }

  if (isPrompt(q)) {
    const item = q.items[0] as QuestionRowItem
    return (
      <form ref={form} class="sq-form" onKeyDown={onKeyDown}>
        <fieldset data-item="0">
          <legend>{item.text}</legend>
          <ItemWhy item={item} />
          <div class="f sq-wrap">
            {item.options.map((option, n) => (
              <Button
                key={option}
                kind={n ? 'default' : 'main'}
                data-pick={`0-${n}`}
                onClick={() => answerSoon(q, [{ id: item.id, choices: [option] }])}
              >
                {option} <Kbd>{n + 1}</Kbd>
              </Button>
            ))}
          </div>
        </fieldset>
      </form>
    )
  }
  return (
    <form
      ref={form}
      class="sq-form"
      onKeyDown={onKeyDown}
      onSubmit={(e) => {
        e.preventDefault()
        if (ready) answerSoon(q, ready)
      }}
    >
      {q.items.map((item, i) => (
        <fieldset key={item.id} data-item={i}>
          <legend>{item.text}</legend>
          <ItemWhy item={item} />
          <div class="opts">
            {item.options.map((option, n) => (
              <label key={option} class="opt">
                <input
                  type={item.kind === 'multi' ? 'checkbox' : 'radio'}
                  name={`${q.id}-${i}`}
                  data-pick={`${i}-${n}`}
                  checked={picks[item.id]?.choices.includes(option) ?? false}
                  onChange={() => setPicks((old) => choose(old, item, option))}
                />
                <span class="grow">
                  <b>{option}</b>
                  {item.details?.[n] && <span class="s m">{item.details[n]}</span>}
                </span>
                {n < 9 && <Kbd>{n + 1}</Kbd>}
              </label>
            ))}
          </div>
          {(item.kind === 'free' || item.allowsOther) && (
            <Field label={item.kind === 'free' ? 'Your answer' : 'Other'}>
              <TextInput
                value={picks[item.id]?.other ?? ''}
                onInput={(e) => {
                  const text = e.currentTarget.value
                  setPicks((old) => typed(old, item, text))
                }}
              />
            </Field>
          )}
        </fieldset>
      ))}
      <div class="f end">
        <Button type="submit" kind="main" disabled={!ready}>
          Send
        </Button>
      </div>
    </form>
  )
}

function ItemWhy({ item }: { item: QuestionRowItem }) {
  return (
    <>
      {item.why && <p class="m">{item.why}</p>}
      {!item.options.length && item.details?.map((d) => <p key={d}>{d}</p>)}
    </>
  )
}
