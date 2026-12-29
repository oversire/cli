// The tooltip of a node of the map: what the item is, when it ends and what it waits for.
import { useEffect, useLayoutEffect, useRef } from 'preact/hooks'
import { resource } from '../../api/resource'
import { StatusGlyph } from '../../ui/StatusGlyph'
import { itemView } from '../work-kit/reads'
import { dateLabel, GLYPHS, type PlanModel, tipFacts } from './mapModel'

export const TIP_ID = 'plan-tip'

// The start of a description as plain text. CSS shows 3 lines of it.
const excerpt = (body: string) =>
  body
    .split('\n')
    .map((l) => l.trim().replace(/^([-*>] |\d+\. )/, ''))
    .filter((l) => l && !/^(#|```|\||---|<!--)/.test(l))
    .join(' ')
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/\*\*|`/g, '')
    .slice(0, 300)

// The item read gives the description, one time for each key.
function useView(key: string) {
  const read = resource(`plan-tip:${key}`, (signal) => itemView(key, signal), [])
  useEffect(() => {
    if (!read.data.peek() && !read.loading.peek()) void read.reload()
  }, [read])
  return read.data.value
}

type Props = { model: PlanModel; node: string; anchor: Element; epic?: string | undefined }

export function NodeTip({ model, node, anchor, epic }: Props) {
  const box = useRef<HTMLDivElement>(null)
  const view = useView(node)
  const glyph = GLYPHS[model.glyph(node)]
  const facts = tipFacts(model, node).filter(([term]) => term !== 'Epic' || !epic)
  if (model.glyph(node) === 'done' && view) facts.push(['Changed', dateLabel(view.updatedAt)])
  if (epic) facts.push(['Epic', epic])
  // Above the node, else below it. It stays in the window.
  useLayoutEffect(() => {
    const el = box.current
    if (!el) return
    const at = anchor.getBoundingClientRect()
    const above = at.top - el.offsetHeight - 8
    const top = above >= 8 ? above : Math.min(at.bottom + 8, innerHeight - el.offsetHeight - 8)
    el.style.top = `${Math.max(8, top)}px`
    el.style.left = `${Math.max(8, Math.min(at.left, innerWidth - el.offsetWidth - 8))}px`
  })
  const text = view?.body && excerpt(view.body)
  return (
    <div ref={box} id={TIP_ID} class="pop node-tip" role="tooltip">
      <div class="f s">
        <StatusGlyph state={glyph.state} />
        <span>{model.word(node)}</span>
        <span class="k">{node}</span>
        <span class="grow" />
        {model.critical(node) && <span class="tag">Critical path</span>}
      </div>
      <div class="t">{model.title(node)}</div>
      {text && <div class="x">{text}</div>}
      {facts.length > 0 && (
        <dl>
          {facts.map(([term, value]) => (
            <div key={term}>
              <dt>{term}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
      )}
      <div class="h">Double-click or press Enter to open the ticket</div>
    </div>
  )
}
