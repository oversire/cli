// Markdown to HTML with the vendored markdown-it and highlight.js, with the options of the Mac app.
// The diagrams and the folded "Technical plan" come from oversire/assets/markdown/diagrams.js.

type Token = {
  type: string
  tag: string
  level: number
  content: string
  info: string
  meta: { linked: true } | null
  children: Token[] | null
  attrGet(name: string): string | null
  attrSet(name: string, value: string): void
}
type Renderer = {
  rules: Record<string, Rule | undefined>
  renderToken(tokens: Token[], i: number, options: object): string
}
type Rule = (tokens: Token[], i: number, options: object, env: object, self: Renderer) => string
type State = { tokens: Token[]; Token: new (type: string, tag: string, nesting: number) => Token }
export type MarkdownIt = {
  render(text: string): string
  use(plugin: unknown): MarkdownIt
  utils: { escapeHtml(text: string): string }
  linkify: { set(o: { fuzzyLink: boolean }): unknown }
  renderer: Renderer
  core: { ruler: { push(name: string, rule: (state: State) => void): void } }
}
type Highlighter = {
  getLanguage(name: string): unknown
  highlight(code: string, o: { language: string; ignoreIllegals: boolean }): { value: string }
  highlightAuto(code: string): { value: string }
}
// The globals that the vendored files set.
export type Libs = {
  markdownit(options: object): MarkdownIt
  markdownitTaskLists?: unknown
  hljs?: Highlighter
}

function highlight(hljs: Highlighter, code: string, lang: string): string {
  try {
    const out =
      lang && hljs.getLanguage(lang)
        ? hljs.highlight(code, { language: lang, ignoreIllegals: true })
        : hljs.highlightAuto(code)
    return `<pre class="hljs"><code>${out.value}</code></pre>`
  } catch {
    return '' // markdown-it then writes the code with no colors
  }
}

function markLinked(children: Token[]): void {
  let links = 0
  for (const child of children) {
    if (child.type === 'link_open') links++
    if (child.type === 'link_close') links--
    if (child.type === 'image' && links > 0) child.meta = { linked: true }
  }
}

// A picture never loads by itself. It is a link, and Markdown puts the image in it when the page gives one.
function pictures(md: MarkdownIt): void {
  const esc = md.utils.escapeHtml
  md.core.ruler.push('linked_pictures', (state) => {
    for (const token of state.tokens) markLinked(token.children ?? [])
  })
  md.renderer.rules.image = (tokens, i) => {
    const t = tokens[i] as Token
    const src = esc(t.attrGet('src') ?? '')
    const alt = esc(t.content || 'Picture')
    // A link in a link is not valid.
    if (t.meta?.linked) return `<span class="pic" data-src="${src}">${alt}</span>`
    return `<a class="pic" data-src="${src}" href="${src}" target="_blank" rel="noopener">${alt}</a>`
  }
}

function otherHosts(md: MarkdownIt, host: string): void {
  md.renderer.rules.link_open = (tokens, i, options, _env, self) => {
    const t = tokens[i] as Token
    const to = /^(?:https?:)?\/\/([^/?#]*)/i.exec(t.attrGet('href') ?? '')?.[1]
    if (to !== undefined && to.toLowerCase() !== host) {
      t.attrSet('target', '_blank')
      t.attrSet('rel', 'noopener')
    }
    return self.renderToken(tokens, i, options)
  }
}

function diagrams(md: MarkdownIt): void {
  const fence = md.renderer.rules.fence
  md.renderer.rules.fence = (tokens, i, options, env, self) => {
    const t = tokens[i] as Token
    if (t.info.trim().split(/\s+/)[0] !== 'mermaid') return fence?.(tokens, i, options, env, self) ?? ''
    return (
      '<div class="mm"><div class="mm-bar">' +
      '<button type="button" class="btn sm ghost mm-s" aria-pressed="false">Source</button>' +
      '<button type="button" class="btn sm ghost mm-x" disabled>Open large</button></div>' +
      '<div class="mm-body"><p class="m">Drawing the diagram</p></div>' +
      `<pre class="mm-src" hidden><code>${md.utils.escapeHtml(t.content)}</code></pre></div>\n`
    )
  }
}

const isH2 = (t: Token) => t.type === 'heading_open' && t.tag === 'h2' && t.level === 0

// "2 changes · 1 test", from the lists under the "Changes" and "Tests" headings.
function planCount(section: Token[]): string {
  const found: Record<string, number> = { changes: 0, tests: 0 }
  let part = ''
  section.forEach((t, i) => {
    if (t.type === 'heading_open' && t.tag === 'h3') part = section[i + 1]?.content.trim().toLowerCase() ?? ''
    if (t.type === 'list_item_open' && t.level === 1 && part in found) found[part] = (found[part] ?? 0) + 1
  })
  return Object.entries(found)
    .filter(([, n]) => n > 0)
    .map(([word, n]) => `${n} ${n === 1 ? word.slice(0, -1) : word}`)
    .join(' · ')
}

// The h2 "Technical plan" and its section, up to the next h2, fold into a closed <details>.
function foldPlan(md: MarkdownIt): void {
  md.core.ruler.push('plan', (state) => {
    const { tokens } = state
    const start = tokens.findIndex(
      (t, i) => isH2(t) && tokens[i + 1]?.content.trim().toLowerCase() === 'technical plan',
    )
    if (start < 0) return
    const next = tokens.findIndex((t, i) => i > start && isH2(t))
    const end = next < 0 ? tokens.length : next
    const html = (content: string) => {
      const token = new state.Token('html_block', '', 0)
      token.content = content
      return token
    }
    const count = planCount(tokens.slice(start + 3, end))
    const summary = count ? `<span class="plan-count">${count}</span>` : ''
    // From the end, so the places stay correct. The heading is three tokens.
    tokens.splice(end, 0, html('</div></details>'))
    tokens.splice(start + 3, 0, html(`${summary}</summary><div>`))
    tokens.splice(start, 0, html('<details class="plan"><summary>'))
  })
}

// host is the host of the page. A link to another host opens a new tab.
export function markdownRenderer(libs: Libs, host: string): MarkdownIt {
  const { hljs } = libs
  const md = libs.markdownit({
    html: false,
    linkify: true,
    breaks: false,
    highlight: (code: string, lang: string) => (hljs ? highlight(hljs, code, lang) : ''),
  })
  md.linkify.set({ fuzzyLink: false }) // README.md is a file, not a host
  if (libs.markdownitTaskLists) md.use(libs.markdownitTaskLists)
  pictures(md)
  otherHosts(md, host)
  diagrams(md)
  foldPlan(md)
  return md
}
