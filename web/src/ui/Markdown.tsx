// The only part that sets innerHTML. The HTML comes from markdown-it with raw HTML off, and from
// mermaid with securityLevel "strict".
import { useEffect, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { notices } from '../shell/notices'
import { theme } from '../shell/prefs'
import highlightURL from '../vendor/highlight.min.js?url'
import markdownItURL from '../vendor/markdown-it.min.js?url'
import taskListsURL from '../vendor/markdown-it-task-lists.min.js?url'
import mermaidURL from '../vendor/mermaid.min.js?url'
import { Button } from './Button'
import { Dialog } from './Dialog'
import { drawDiagrams } from './diagram'
import { type Highlighter, type Libs, type MarkdownIt, markdownRenderer } from './markdownRenderer'

const loading = new Map<string, Promise<void>>()

// The vendored files are plain scripts. Each one loads one time, on first use.
function script(url: string): Promise<void> {
  let done = loading.get(url)
  if (!done) {
    done = new Promise((ok, fail) => {
      const el = document.createElement('script')
      el.src = url
      el.async = false // they run in the order of the calls
      el.onload = () => ok()
      el.onerror = () => {
        notices.newVersion() // an update of the daemon removes the old files
        el.remove()
        loading.delete(url)
        fail(new Error('A file of this page did not load.'))
      }
      document.head.append(el)
    })
    loading.set(url, done)
  }
  return done
}

export async function loadHighlighter(): Promise<Highlighter | undefined> {
  await script(highlightURL)
  return (window as unknown as Libs).hljs
}

let renderer: MarkdownIt | undefined

async function load(): Promise<MarkdownIt> {
  await Promise.all([markdownItURL, taskListsURL, highlightURL].map(script))
  renderer ??= markdownRenderer(window as unknown as Libs, location.host)
  return renderer
}

// A new value when the colors of the page change.
function useColors(): string {
  const [system, setSystem] = useState(0)
  useEffect(() => {
    const dark = matchMedia('(prefers-color-scheme: dark)')
    const change = () => setSystem((n) => n + 1)
    dark.addEventListener('change', change)
    return () => dark.removeEventListener('change', change)
  }, [])
  return `${theme.value}:${system}`
}

type Image = (src: string) => Promise<string | undefined>

// The page gives the pictures that it can read. Each other one stays a link.
function showPictures(at: HTMLElement, image: Image): void {
  for (const el of at.querySelectorAll<HTMLElement>('.pic')) {
    const src = el.dataset.src ?? ''
    void image(src).then(
      (url) => {
        if (!url) return
        const img = document.createElement('img')
        img.src = url
        img.alt = el.textContent ?? ''
        el.replaceChildren(img)
      },
      () => {}, // the link stays
    )
  }
}

// The clicks in the HTML: the source of a diagram, and the diagram large.
function onClick(e: MouseEvent, large: (svg: SVGSVGElement) => void): void {
  const target = e.target as Element
  const box = target.closest('.mm')
  if (!box) return
  const source = target.closest('.mm-s')
  if (source) {
    const show = source.getAttribute('aria-pressed') !== 'true'
    source.setAttribute('aria-pressed', String(show))
    box.querySelector('.mm-src')?.toggleAttribute('hidden', !show)
    box.querySelector('.mm-body')?.toggleAttribute('hidden', show)
  } else if (target.closest('.mm-x, .mm-body svg')) {
    const svg = box.querySelector<SVGSVGElement>('.mm-body svg')
    if (svg) large(svg)
  }
}

function Large({ svg, onClose }: { svg: SVGSVGElement; onClose(): void }) {
  const at = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const copy = svg.cloneNode(true) as SVGSVGElement
    copy.style.maxWidth = 'none'
    at.current?.replaceChildren(copy)
  }, [svg])
  return (
    <Dialog title="Diagram" width={1200} onClose={onClose}>
      <div ref={at} class="mm-large" />
      <div class="f end">
        <Button onClick={onClose}>Close</Button>
      </div>
    </Dialog>
  )
}

export function Markdown({ text, image }: { text: string; image?: Image }) {
  const box = useRef<HTMLDivElement>(null)
  const [md, setMd] = useState(renderer)
  const [error, setError] = useState('')
  const [large, setLarge] = useState<SVGSVGElement>()
  const colors = useColors()
  const pictures = useRef(image)
  pictures.current = image

  useEffect(() => {
    const failed = (err: Error) => setError(err.message)
    if (!md) load().then(setMd, failed)
  }, [md])

  useLayoutEffect(() => {
    const at = box.current
    if (!at || !md) return
    const open = at.querySelector('details.plan')?.hasAttribute('open')
    at.innerHTML = md.render(text)
    if (open) at.querySelector('details.plan')?.setAttribute('open', '')
    if (pictures.current) showPictures(at, pictures.current)
  }, [md, text])

  useEffect(() => {
    const at = box.current
    if (!at || !md || !at.querySelector('.mm')) return
    script(mermaidURL).then(
      () => drawDiagrams((window as unknown as { mermaid: Parameters<typeof drawDiagrams>[0] }).mermaid, at),
      (err: Error) => setError(err.message),
    )
  }, [md, text, colors])

  useEffect(() => {
    const at = box.current
    if (!at) return
    const click = (e: MouseEvent) => onClick(e, setLarge)
    at.addEventListener('click', click)
    return () => at.removeEventListener('click', click)
  }, [])

  return (
    <>
      {error && <p class="s m">{error}</p>}
      {!md && <pre class="md-raw">{text}</pre>}
      <div ref={box} class="md" />
      {large && <Large svg={large} onClose={() => setLarge(undefined)} />}
    </>
  )
}
