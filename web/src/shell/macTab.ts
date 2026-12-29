// The link to the window of OverSire.app: the view and the mark of the tab, and new tabs of a pinned tab.
import { current, href } from './router'
import { pageView } from './title'

// icon is a PNG data URL. A template icon takes the text color of the tab.
type TabMessage = { view: string; icon?: string; template: boolean } | { open: string }
type Shim = { postMessage(m: TabMessage): void }

const shim = (): Shim | undefined =>
  (window as { webkit?: { messageHandlers?: { oversireTab?: Shim } } }).webkit?.messageHandlers?.oversireTab

export const pinnedTab = (): boolean => document.documentElement.dataset.tab === 'pinned'

// Not window.open: after a write it has no click of the user, and the window refuses it.
export function openTab(to: string): boolean {
  const app = shim()
  app?.postMessage({ open: href(to) })
  return app !== undefined
}

// The mark of the sidebar: the project of a project, epic or item page, else the navigation icon.
function markOf(path: string): Element | null {
  const [head, second = ''] = path.split('/')
  const key =
    head === 'item' ? second.replace(/-\d+$/, '') : head === 'project' || head === 'epic' ? second : ''
  const project = key && href(`project/${key.toUpperCase()}`)
  return (
    (project ? document.querySelector(`.side a.nav[href="${CSS.escape(project)}"] .pj`) : null) ??
    document.querySelector('.side a.nav[aria-current] svg')
  )
}

async function load(src: string): Promise<HTMLImageElement> {
  const image = new Image()
  image.src = src
  await image.decode()
  return image
}

// The mark at two pixels for each point: 18 points for a project, 14 for an icon.
async function picture(mark: Element): Promise<string> {
  const icon = mark instanceof SVGElement
  const size = icon ? 28 : 36
  const canvas = Object.assign(document.createElement('canvas'), { width: size, height: size })
  const pen = canvas.getContext('2d') as CanvasRenderingContext2D
  const image = mark.querySelector('img')
  if (icon) {
    const svg = mark.cloneNode(true) as SVGElement
    const look = {
      xmlns: 'http://www.w3.org/2000/svg',
      width: size,
      height: size,
      fill: 'none',
      stroke: '#000',
      'stroke-width': 1.5,
      'stroke-linecap': 'round',
      'stroke-linejoin': 'round',
    }
    for (const [name, value] of Object.entries(look)) svg.setAttribute(name, String(value))
    pen.drawImage(await load(`data:image/svg+xml,${encodeURIComponent(svg.outerHTML)}`), 0, 0)
    return canvas.toDataURL()
  }
  pen.roundRect(0, 0, size, size, 10)
  pen.clip()
  if (image) pen.drawImage(await load(image.src), 0, 0, size, size)
  else {
    const style = getComputedStyle(mark)
    pen.fillStyle = style.backgroundColor
    pen.fillRect(0, 0, size, size)
    pen.fillStyle = style.color
    pen.font = `600 20px ${style.fontFamily}`
    pen.textAlign = 'center'
    pen.textBaseline = 'middle'
    pen.fillText(mark.textContent ?? '', size / 2, size / 2 + 1)
  }
  return canvas.toDataURL()
}

// Tells the window on each change of the page. In a browser it does nothing.
export function startMacTab(): void {
  const app = shim()
  if (!app) return
  let sent = ''
  const tell = async () => {
    if (!document.querySelector('.side')) return
    const view = pageView()
    const mark = markOf(current.peek().path)
    // The ground color in the head changes with the theme, and then the colors of a letter too.
    const key = `${view} ${mark?.outerHTML} ${document.querySelector<HTMLMetaElement>('meta[name=theme-color]')?.content}`
    if (key === sent) return
    sent = key
    // A picture that does not load leaves a tab with a plain icon.
    const icon = mark ? await picture(mark).catch(() => undefined) : undefined
    if (key === sent)
      app.postMessage({ view, template: mark instanceof SVGElement, ...(icon ? { icon } : {}) })
  }
  new MutationObserver(() => void tell()).observe(document.documentElement, {
    subtree: true,
    childList: true,
    attributeFilter: ['src', 'aria-current', 'content'],
  })
}
